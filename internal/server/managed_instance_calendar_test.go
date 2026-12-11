package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// An imported Gmail account reads its calendars the way one connected in
// Gofer does, and an import made before that is healed by the next rerun.

func (g *fakeGoogle) calendarListCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calendarLists
}

func (g *fakeGoogle) answerCalendarList(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calendarStatus = status
}

// calendarState is whether the owner's accounts list shows the account's
// calendars syncing, and its calendars by remote id with their selection.
func (f *instanceFixture) calendarState(owner, account string) (syncing bool, selected map[string]bool) {
	f.t.Helper()
	selected = map[string]bool{}
	if err := f.app.storage.routing.WithUser(f.t.Context(), owner, func(db *storage.DB) error {
		accounts, err := db.GetAccounts(f.t.Context(), owner)
		if err != nil {
			return err
		}
		for _, item := range accounts {
			syncing = syncing || (item.ID == account && item.CalendarSyncEnabled)
		}
		sources, err := db.ListCalendarSourcesForAccount(f.t.Context(), owner, account)
		for _, source := range sources {
			selected[source.RemoteID] = source.IsSelected
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return syncing, selected
}

func (f *instanceFixture) waitFor(what string, done func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// settle gives work that should not start the time it would take to show.
func settle() { time.Sleep(500 * time.Millisecond) }

func (f *instanceFixture) waitForPrimaryCalendar(owner, account string) {
	f.t.Helper()
	f.waitFor("the primary calendar selected", func() bool {
		syncing, selected := f.calendarState(owner, account)
		return syncing && selected["alex-primary"] && !selected["team"]
	})
}

func TestGmailImportDiscoversCalendars(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	code, answer := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	if code != http.StatusCreated {
		t.Fatalf("import = %d %+v", code, answer)
	}
	f.waitForPrimaryCalendar(f.owner(edgeAlex), answer.AccountID)
	// The list was read with the access token the import redeemed.
	if f.google.tokenCalls() != 1 || f.google.calendarListCalls() != 1 {
		t.Fatalf("%d redeems, %d calendar lists", f.google.tokenCalls(), f.google.calendarListCalls())
	}
}

func TestGmailAlreadyImportedHealsMissingCalendars(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	// Google failing the list leaves the import done and the account usable,
	// with no calendars: an import made before discovery looks the same.
	f.google.answerCalendarList(http.StatusInternalServerError)
	code, first := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	if code != http.StatusCreated {
		t.Fatalf("import with Calendar failing = %d %+v", code, first)
	}
	owner := f.owner(edgeAlex)
	f.waitFor("the failed calendar list", func() bool { return f.google.calendarListCalls() == 1 })
	settle()
	if syncing, selected := f.calendarState(owner, first.AccountID); syncing || len(selected) != 0 {
		t.Fatalf("after a failed list: syncing %v, calendars %v", syncing, selected)
	}
	if ids := f.accountIDs(owner); len(ids) != 1 || ids[0] != first.AccountID {
		t.Fatalf("accounts %v", ids)
	}
	if token, err := f.app.credentials.GetOAuthTokenForUser(t.Context(), owner, first.AccountID); err != nil || token != "access-1" {
		t.Fatalf("token after a failed list = %q %v", token, err)
	}

	// By the next push the redeemed access token has expired.
	if _, err := f.app.storage.central.Write().Exec(`UPDATE gofer_mailbox_credentials SET expires_at=? WHERE account_id=?`, time.Now().Add(-time.Hour), first.AccountID); err != nil {
		t.Fatal(err)
	}
	f.google.answerCalendarList(0)
	f.restart()
	code, again := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	if code != http.StatusOK || again.Status != "already-imported" || again.AccountID != first.AccountID {
		t.Fatalf("rerun = %d %+v", code, again)
	}
	f.waitForPrimaryCalendar(owner, first.AccountID)
	f.google.mu.Lock()
	listedWith := f.google.calendarAuth
	f.google.mu.Unlock()
	if f.google.calendarListCalls() != 2 || f.ledgerRows(edgeAlex) != 1 || listedWith == "Bearer access-1" || f.google.tokenCalls() < 2 {
		t.Fatalf("%d calendar lists, %d ledger rows, listed with %q after %d redeems", f.google.calendarListCalls(), f.ledgerRows(edgeAlex), listedWith, f.google.tokenCalls())
	}

	// A person's own choice stands: with calendars listed, a rerun reads none.
	code, _ = f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	settle()
	if code != http.StatusOK || f.google.calendarListCalls() != 2 {
		t.Fatalf("second rerun = %d, %d calendar lists", code, f.google.calendarListCalls())
	}
}

func TestDeletedGmailImportIsNotHealed(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	f.google.answerCalendarList(http.StatusInternalServerError)
	_, first := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	owner := f.owner(edgeAlex)
	f.waitFor("the failed calendar list", func() bool { return f.google.calendarListCalls() == 1 })
	if err := f.accounts().DeleteAccount(t.Context(), owner, first.AccountID, f.app.imap.Cleanup); err != nil {
		t.Fatal(err)
	}
	f.google.answerCalendarList(0)
	code, again := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	settle()
	if code != http.StatusOK || again.Status != "already-imported" || len(f.accountIDs(owner)) != 0 || f.google.calendarListCalls() != 1 {
		t.Fatalf("rerun after delete = %d %+v, accounts %v, %d calendar lists", code, again, f.accountIDs(owner), f.google.calendarListCalls())
	}
}
