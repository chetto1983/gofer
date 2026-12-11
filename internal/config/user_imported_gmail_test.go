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
