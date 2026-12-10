package handler

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// In managed mode under a base path, a Gmail sign-in through the Google relay
// names Gofer's callback under the path: the relay forwards the browser to
// exactly that address, and nothing answers it at the origin's root.
func TestManagedGmailRelayCallbackKeepsTheBasePath(t *testing.T) {
	f := newUserOAuthFixtureWithConfig(t, nil, func(cfg *mailauth.Config) {
		cfg.BaseURL = "https://gofer.test/MailClient"
		cfg.GoogleRelayURL = "https://relay.example.net/google"
	})
	network := f.h.network
	syncer := mail.NewSyncOrchestrator(f.h.db, nil, nil, nil)
	worker, err := mail.NewUserIMAP(f.h.userStorageContext, f.h.userAccounts, store.NewBlobStore(t.TempDir()), syncer.Events())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.cancel(); worker.Wait() })
	base := &Handler{db: f.h.db, auth: f.h.auth, syncer: syncer}
	base.SetNetworkConfig(network)
	mux := http.NewServeMux()
	if err := base.RegisterUserStorageRoutes(f.h.userStorageContext, mux, f.h.userStorage, UserStorageOptions{Accounts: f.h.userAccounts, IMAP: worker, Credentials: f.h.userCredentials}); err != nil {
		t.Fatal(err)
	}

	const path = "/api/accounts/oauth2/authorize"
	form := url.Values{"provider": {"gmail"}, "email_address": {"ines.varga@mail.test"}, auth.CSRFFormFieldName: {csrfProofForSession(t, f.h.auth, f.sessions["alice"].Token, path)}}
	rec := httptest.NewRecorder()
	network.ServeUnderBasePath(base.auth.Middleware(mux)).ServeHTTP(rec, f.request("alice", http.MethodPost, "https://gofer.test/MailClient"+path, form.Encode()))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("authorize = %d %s", rec.Code, rec.Body.String())
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := location.Query().Get("redirect_uri"); got != "https://relay.example.net/google" {
		t.Fatalf("redirect_uri = %q, want the relay", got)
	}
	_, relayed, ok := strings.Cut(location.Query().Get("state"), ".")
	if !ok {
		t.Fatalf("state %q names no callback", location.Query().Get("state"))
	}
	callback, err := base64.RawURLEncoding.DecodeString(relayed)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://gofer.test/MailClient" + mailauth.GoogleMailboxCallbackPath; string(callback) != want {
		t.Fatalf("relayed callback = %q, want %q", callback, want)
	}
}
