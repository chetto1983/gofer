package auth

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const instanceDeletionSam = "5c1f0e7a-0000-4000-8000-000000000002"

// newInstanceDeletionManager is a managed Gofer with per-user stores, where
// the external person Alex has one mailbox and a signed-in session.
func newInstanceDeletionManager(t *testing.T) (*Manager, *storage.AccountRouting, string) {
	t.Helper()
	now := time.Date(2026, time.December, 14, 9, 0, 0, 0, time.UTC)
	m := newDeterministicManager(t, &fixedClock{now: now}, secureTokenGenerator{})
	stores, err := storage.NewUserStores(m.db, storage.UserStoreOptions{MaxOpen: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := stores.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	r, err := storage.NewAccountRouting(stores)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetUserStorage(r); err != nil {
		t.Fatal(err)
	}
	if _, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, externalTestSubject); err != nil {
		t.Fatal(err)
	}
	entry, err := r.ReserveAccount(t.Context(), externalTestSubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CompleteAccountCreation(t.Context(), externalTestSubject, entry.AccountID, func(db *storage.DB) error {
		_, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,email_address) VALUES(?,?,'alex@example.com')`, entry.AccountID, externalTestSubject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateAuthenticatedSession(t.Context(), externalTestSubject, "Alex's browser", AuthenticationMethodPassword, AssuranceLevelSingleFactor); err != nil {
		t.Fatal(err)
	}
	return m, r, entry.AccountID
}

func instanceDeletionEvents(t *testing.T, m *Manager, userID string) int {
	t.Helper()
	var events int
	if err := m.db.Read().QueryRow(`SELECT COUNT(*) FROM auth_events WHERE event_type=? AND reason=? AND subject_user_id=?`,
		AuthEventUserDeletionStarted, AuthEventReasonInstanceAction, userID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	return events
}

func TestPrepareInstanceUserDeletionMarksActiveUser(t *testing.T) {
	m, r, account := newInstanceDeletionManager(t)
	result, err := m.PrepareInstanceUserDeletion(t.Context(), externalTestIssuer, externalTestSubject)
	if err != nil || result == nil || result.Resumed || result.TargetUserID != externalTestSubject ||
		!slices.Equal(result.AccountIDs, []string{account}) {
		t.Fatalf("PrepareInstanceUserDeletion() = %#v, %v", result, err)
	}
	var status, startedBy string
	var pending, liveSessions int
	if err := m.db.Read().QueryRow(`SELECT status, deletion_pending, deletion_started_by FROM users WHERE id=?`, externalTestSubject).
		Scan(&status, &pending, &startedBy); err != nil {
		t.Fatal(err)
	}
	if status != string(UserStatusDisabled) || pending != 1 || startedBy != externalTestSubject {
		t.Fatalf("user status=%q pending=%d started_by=%q", status, pending, startedBy)
	}
	if err := m.db.Read().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id=? AND revoked_at IS NULL`, externalTestSubject).Scan(&liveSessions); err != nil || liveSessions != 0 {
		t.Fatalf("live sessions %d, %v", liveSessions, err)
	}
	if events := instanceDeletionEvents(t, m, externalTestSubject); events != 1 {
		t.Fatalf("%d deletion events from the instance", events)
	}
	var store string
	if err := m.db.Read().QueryRow(`SELECT state FROM gofer_user_store_directory WHERE user_id=?`, externalTestSubject).Scan(&store); err != nil || store != "removing" {
		t.Fatalf("store state %q, %v", store, err)
	}
	if state, err := r.AccountStateForUser(t.Context(), externalTestSubject, account); err != nil || state != storage.AccountDeleting {
		t.Fatalf("account state %v, %v", state, err)
	}
}

func TestPrepareInstanceUserDeletionAbsentSubject(t *testing.T) {
	m, _, _ := newInstanceDeletionManager(t)
	snapshot := func() (rows [4]int) {
		t.Helper()
		if err := m.db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM users WHERE deletion_pending=1 OR status<>'active'),
			(SELECT COUNT(*) FROM auth_events), (SELECT COUNT(*) FROM audit_events)`).Scan(&rows[0], &rows[1], &rows[2], &rows[3]); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := snapshot()
	for _, probe := range []struct{ issuer, subject string }{
		{externalTestIssuer, instanceDeletionSam},
		// The same subject under another issuer is another person.
		{"http://127.0.0.1:9081", externalTestSubject},
	} {
		if result, err := m.PrepareInstanceUserDeletion(t.Context(), probe.issuer, probe.subject); result != nil || !errors.Is(err, ErrInstanceUserAbsent) {
			t.Fatalf("%s %s = %#v, %v", probe.issuer, probe.subject, result, err)
		}
	}
	if after := snapshot(); after != before {
		t.Fatalf("an absent subject changed rows: %v -> %v", before, after)
	}
}

func TestPrepareInstanceUserDeletionRefusesAdministratorAndOwner(t *testing.T) {
	m, _, _ := newInstanceDeletionManager(t)
	now := time.Date(2026, time.December, 14, 9, 0, 0, 0, time.UTC)
	insertActiveUser(t, m, "administrator", true, now)
	if _, err := m.EnsureExternalUser(t.Context(), externalTestIssuer, instanceDeletionSam); err != nil {
		t.Fatal(err)
	}
	// The schema keeps an administrator from ever being an issuer's subject,
	// so no subject reaches one.
	const administratorSubject = "5c1f0e7a-0000-4000-8000-000000000003"
	if _, err := m.db.Write().Exec(`INSERT INTO auth_identities (id, user_id, provider, issuer, subject) VALUES ('administrator-link', 'administrator', 'oidc', ?, ?)`,
		externalTestIssuer, administratorSubject); err == nil {
		t.Fatal("an administrator was linked to an issuer's subject")
	}
	if result, err := m.PrepareInstanceUserDeletion(t.Context(), externalTestIssuer, administratorSubject); result != nil || !errors.Is(err, ErrInstanceUserAbsent) {
		t.Fatalf("administrator's subject = %#v, %v", result, err)
	}
	if _, err := m.db.Write().Exec(`INSERT INTO auth_system_state (id, initialized, owner_user_id, initialized_at) VALUES (1, 1, ?, ?)`, instanceDeletionSam, now); err != nil {
		t.Fatal(err)
	}
	if result, err := m.PrepareInstanceUserDeletion(t.Context(), externalTestIssuer, instanceDeletionSam); result != nil || !errors.Is(err, ErrAdministratorUserDeletionTargetInvalid) {
		t.Fatalf("setup owner = %#v, %v", result, err)
	}
	for _, user := range []string{"administrator", instanceDeletionSam} {
		var status string
		var pending int
		if err := m.db.Read().QueryRow(`SELECT status, deletion_pending FROM users WHERE id=?`, user).Scan(&status, &pending); err != nil ||
			status != string(UserStatusActive) || pending != 0 {
			t.Fatalf("%s after refusal: status=%q pending=%d %v", user, status, pending, err)
		}
		if events := instanceDeletionEvents(t, m, user); events != 0 {
			t.Fatalf("%s: %d deletion events", user, events)
		}
	}
}

func TestPrepareInstanceUserDeletionResumes(t *testing.T) {
	m, _, account := newInstanceDeletionManager(t)
	if _, err := m.PrepareInstanceUserDeletion(t.Context(), externalTestIssuer, externalTestSubject); err != nil {
		t.Fatal(err)
	}
	result, err := m.PrepareInstanceUserDeletion(t.Context(), externalTestIssuer, externalTestSubject)
	if err != nil || result == nil || !result.Resumed || !slices.Equal(result.AccountIDs, []string{account}) {
		t.Fatalf("second PrepareInstanceUserDeletion() = %#v, %v", result, err)
	}
	if events := instanceDeletionEvents(t, m, externalTestSubject); events != 1 {
		t.Fatalf("%d deletion events after a resume", events)
	}
}
