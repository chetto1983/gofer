package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func countingDiscovery(errs ...error) (func(context.Context) (userCalendarDiscovery, error), *int) {
	calls := 0
	return func(context.Context) (userCalendarDiscovery, error) {
		calls++
		if calls <= len(errs) {
			return userCalendarDiscovery{}, errs[calls-1]
		}
		return userCalendarDiscovery{message: "listed"}, nil
	}, &calls
}

// A sync or a contacts pull that refreshes the same token while the calendars
// are listed changes the grant's revision; the listing is read again.
func TestCalendarDiscoveryRetriesWhenTheGrantChanges(t *testing.T) {
	run, calls := countingDiscovery(mailauth.ErrMailboxAuthorizationChanged, storage.ErrCalendarDiscoveryChanged, config.ErrAccountServicesChanged)
	result, err := retryChangedCalendarDiscovery(t.Context(), time.Millisecond, run)
	if err != nil || result.message != "listed" || *calls != 4 {
		t.Fatalf("= %+v, %v after %d calls, want listed after 4", result, err, *calls)
	}
}

func TestCalendarDiscoveryDoesNotRetryOtherErrors(t *testing.T) {
	refused := errors.New("provider refused")
	run, calls := countingDiscovery(refused)
	if _, err := retryChangedCalendarDiscovery(t.Context(), time.Millisecond, run); !errors.Is(err, refused) || *calls != 1 {
		t.Fatalf("= %v after %d calls, want the refusal after 1", err, *calls)
	}
}

func TestCalendarDiscoveryGivesUpOnAGrantThatKeepsChanging(t *testing.T) {
	changed := make([]error, calendarDiscoveryAttempts+1)
	for i := range changed {
		changed[i] = mailauth.ErrMailboxAuthorizationChanged
	}
	run, calls := countingDiscovery(changed...)
	if _, err := retryChangedCalendarDiscovery(t.Context(), time.Millisecond, run); !errors.Is(err, mailauth.ErrMailboxAuthorizationChanged) || *calls != calendarDiscoveryAttempts {
		t.Fatalf("= %v after %d calls, want the change after %d", err, *calls, calendarDiscoveryAttempts)
	}
}

func TestCalendarDiscoveryStopsWaitingWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	run, calls := countingDiscovery(mailauth.ErrMailboxAuthorizationChanged)
	start := time.Now()
	if _, err := retryChangedCalendarDiscovery(ctx, time.Hour, run); !errors.Is(err, context.Canceled) || *calls != 1 || time.Since(start) > time.Second {
		t.Fatalf("= %v after %d calls in %v, want canceled after 1 at once", err, *calls, time.Since(start))
	}
}
