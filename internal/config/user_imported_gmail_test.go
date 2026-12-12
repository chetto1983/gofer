package config

import (
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestClaimImportedSubjectOnlyForTheImportedMailbox(t *testing.T) {
	_, _, accounts := newUserAccountTestStore(t)
	const placeholder = "aura-import:source-1"
	imported, err := accounts.CreateAccount(t.Context(), "alice", gmailAccountTestRequest(placeholder, "lena@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.CreateAccount(t.Context(), "alice", gmailAccountTestRequest("google-other", "other@example.com")); err != nil {
		t.Fatal(err)
	}
	subject := func() string {
		var got string
		if err := accounts.WithAccount(t.Context(), imported.ID, func(_ *AccountStore, db *storage.DB, _ string) error {
			return db.Read().QueryRow(`SELECT provider_account_id FROM accounts WHERE id=?`, imported.ID).Scan(&got)
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	for _, refused := range []struct {
		name, owner, placeholder, subject, email string
		want                                     error
	}{
		{"another address", "alice", placeholder, "google-robin", "robin@example.com", ErrImportedMailboxMismatch},
		{"an id another account has", "alice", placeholder, "google-other", "lena@example.com", ErrMailboxExists},
		{"a stale placeholder", "alice", "aura-import:source-2", "google-lena", "lena@example.com", ErrImportedMailboxMismatch},
		{"no id", "alice", placeholder, " ", "lena@example.com", ErrImportedMailboxMismatch},
		{"the placeholder itself", "alice", placeholder, placeholder, "lena@example.com", ErrImportedMailboxMismatch},
		{"another owner", "bob", placeholder, "google-lena", "lena@example.com", nil},
	} {
		err := accounts.ClaimImportedSubject(t.Context(), refused.owner, imported.ID, refused.placeholder, gmailAccountTestRequest(refused.subject, refused.email))
		if err == nil || refused.want != nil && !errors.Is(err, refused.want) {
			t.Errorf("%s: err = %v, want %v", refused.name, err, refused.want)
		}
		if got := subject(); got != placeholder {
			t.Fatalf("%s: the account became %q", refused.name, got)
		}
	}

	if err := accounts.ClaimImportedSubject(t.Context(), "alice", imported.ID, placeholder, gmailAccountTestRequest("google-lena", "LENA@example.com")); err != nil {
		t.Fatal(err)
	}
	if got := subject(); got != "google-lena" {
		t.Fatalf("the account is %q after its claim", got)
	}
	if err := accounts.ClaimImportedSubject(t.Context(), "alice", imported.ID, placeholder, gmailAccountTestRequest("google-lena-2", "lena@example.com")); !errors.Is(err, ErrImportedMailboxMismatch) {
		t.Fatalf("a second claim = %v", err)
	}
}

// A draft or a sent message waiting on an imported account names its mailbox
// by the import's placeholder; left there, it would no longer be found.
func TestClaimImportedSubjectMovesDraftsAndSendReceipts(t *testing.T) {
	_, _, accounts := newUserAccountTestStore(t)
	const placeholder = "aura-import:source-1"
	imported, err := accounts.CreateAccount(t.Context(), "alice", gmailAccountTestRequest(placeholder, "lena@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := accounts.CreateAccount(t.Context(), "alice", gmailAccountTestRequest("google-other", "other@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	inStore := func(fn func(*storage.DB) error) {
		t.Helper()
		if err := accounts.WithAccount(t.Context(), imported.ID, func(_ *AccountStore, db *storage.DB, _ string) error { return fn(db) }); err != nil {
			t.Fatal(err)
		}
	}
	inStore(func(db *storage.DB) error {
		for _, row := range []struct{ key, account, subject string }{
			{"moves", imported.ID, placeholder},
			{"another mailbox", imported.ID, "google-earlier"},
			{"another account", other.ID, placeholder},
		} {
			if _, err := db.Write().Exec(`INSERT INTO gofer_provider_draft_states(account_id,draft_key,provider,mailbox_subject,folder_id) VALUES(?,?,'gmail',?,'drafts')`, row.account, row.key, row.subject); err != nil {
				return err
			}
			if _, err := db.Write().Exec(`INSERT INTO outgoing_sends(id,account_id,transport,envelope_from,send_after,mime_data,attempt_count,status) VALUES(?,?,'gmail','lena@example.com','2026-03-02 09:00:00',x'4d494d45',1,'pending')`, row.key, row.account); err != nil {
				return err
			}
			if _, err := db.Write().Exec(`INSERT INTO gofer_provider_send_receipts(send_id,provider,mailbox_subject) VALUES(?,'gmail',?)`, row.key, row.subject); err != nil {
				return err
			}
		}
		return nil
	})
	check := func(when, moved string) {
		t.Helper()
		want := map[string]string{"moves": moved, "another mailbox": "google-earlier", "another account": placeholder}
		inStore(func(db *storage.DB) error {
			for key, subject := range want {
				var draft, receipt string
				if err := db.Read().QueryRow(`SELECT (SELECT mailbox_subject FROM gofer_provider_draft_states WHERE draft_key=?),(SELECT mailbox_subject FROM gofer_provider_send_receipts WHERE send_id=?)`, key, key).Scan(&draft, &receipt); err != nil {
					return err
				}
				if draft != subject || receipt != subject {
					t.Errorf("%s, %s: draft of %q and receipt of %q, want %q", when, key, draft, receipt, subject)
				}
			}
			return nil
		})
	}

	if err := accounts.ClaimImportedSubject(t.Context(), "alice", imported.ID, placeholder, gmailAccountTestRequest("google-robin", "robin@example.com")); !errors.Is(err, ErrImportedMailboxMismatch) {
		t.Fatalf("another mailbox's claim = %v", err)
	}
	check("after a refused claim", placeholder)
	if err := accounts.ClaimImportedSubject(t.Context(), "alice", imported.ID, placeholder, gmailAccountTestRequest("google-lena", "lena@example.com")); err != nil {
		t.Fatal(err)
	}
	check("after the claim", "google-lena")
}
