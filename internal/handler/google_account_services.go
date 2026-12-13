package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// startGoogleAccountServices reads, without the caller waiting, what a
// connected Google account holds beside its mail: its contacts and its
// calendars, with the primary one selected. With per-user stores the
// account hooks have already woken the contacts, and the calendars are read
// only for an account that has never listed any, so the choices a person
// made stand and a deleted account is left alone.
func (h *Handler) startGoogleAccountServices(ctx context.Context, owner, account, accessToken string) {
	if h.userStorage != nil {
		h.startUserCalendars(ctx, account)
		return
	}
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.SyncContactAccount(bg, account); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
			log.Printf("contacts sync %s after gmail connect: %v", account, err)
		}
	}()
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.discoverGoogleCalendarSources(bg, owner, account, accessToken, nil); err != nil {
			log.Printf("calendar discovery %s after gmail connect: %v", account, err)
		}
	}()
}

// startUserCalendars reads the calendars of a connected Google or Outlook
// account that has never listed any.
func (h *Handler) startUserCalendars(ctx context.Context, account string) {
	if h.userIMAP == nil {
		return
	}
	var owner string
	listed := true
	err := h.userAccounts.WithAccount(ctx, account, func(_ *config.AccountStore, db *storage.DB, user string) error {
		owner = user
		return db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM calendar_sources WHERE user_id=? AND account_id=?)`, user, account).Scan(&listed)
	})
	if err != nil || listed {
		if err != nil && !errors.Is(err, storage.ErrAccountRoute) {
			log.Printf("calendar discovery after connect: %v", err)
		}
		return
	}
	err = h.userIMAP.StartBackgroundService(h.userStorageContext, func(ctx context.Context) {
		result, err := retryChangedCalendarDiscovery(ctx, calendarDiscoveryRetryWait, func(ctx context.Context) (userCalendarDiscovery, error) {
			return h.runUserCalendarDiscovery(ctx, owner, account, nil, nil, false)
		})
		if err == nil && result.failed {
			// The message quotes the provider's answer, which the log does not.
			err = fmt.Errorf("the calendars of account %s could not be listed", account)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("calendar discovery after connect: %v", err)
		}
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("calendar discovery after connect: %v", err)
	}
}

const (
	calendarDiscoveryAttempts  = 4
	calendarDiscoveryRetryWait = 2 * time.Second
)

// retryChangedCalendarDiscovery runs a discovery again when it ended because
// the grant or the account changed under it, the errors the Calendar form
// answers with "try again". A mail sync or a contacts pull that refreshes
// the same token while the calendars are listed is enough, and nothing
// else lists the calendars of an account that has none.
func retryChangedCalendarDiscovery(ctx context.Context, wait time.Duration, run func(context.Context) (userCalendarDiscovery, error)) (userCalendarDiscovery, error) {
	for attempt := 1; ; attempt++ {
		result, err := run(ctx)
		changed := errors.Is(err, mailauth.ErrMailboxAuthorizationChanged) || errors.Is(err, storage.ErrCalendarDiscoveryChanged) || errors.Is(err, config.ErrAccountServicesChanged)
		if !changed || attempt == calendarDiscoveryAttempts {
			return result, err
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(wait):
		}
	}
}
