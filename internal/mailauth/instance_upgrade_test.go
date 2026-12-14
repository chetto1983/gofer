package mailauth

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
)

// A system database from an earlier build has credentials without the
// columns, and the oldest without the tables, that this one reads. Opening
// it adds them and keeps the rows, and the grants keep refreshing: a
// credential that never recorded its client is never judged by it, and one
// that never recorded an app is of Gofer's own sign-in.
func TestCredentialsFromAnEarlierBuildKeepRefreshing(t *testing.T) {
	withoutApp := `ALTER TABLE gofer_mailbox_credentials DROP COLUMN provider_app`
	for name, build := range map[string]struct {
		client string
		undo   []string
	}{
		"before the instance routes": {"", []string{
			withoutApp,
			`ALTER TABLE gofer_mailbox_credentials DROP COLUMN client_id`,
			`DROP TABLE gofer_instance_provider_apps`,
			`DROP TABLE instance_imports`,
			`DROP TABLE instance_removed_subjects`,
		}},
		"before the issuing app was recorded": {"client", []string{withoutApp}},
	} {
		t.Run(name, func(t *testing.T) {
			var refreshes atomic.Int32
			f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				refreshes.Add(1)
				if r.FormValue("client_id") != "client" {
					t.Errorf("refreshed with client %q, want Gofer's own", r.FormValue("client_id"))
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"fresh","token_type":"Bearer","expires_in":3600}`))
			}))
			f.grant(t, "alice", "stale", "refresh", true, "")
			f.grant(t, "outlook", "stale", "refresh", true, "")
			for _, statement := range build.undo {
				if _, err := f.system.Write().Exec(statement); err != nil {
					t.Fatal(err)
				}
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			service, err := NewUserCredentials(ctx, f.service.codec.config, f.routing, testMailboxCredentialKey)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { cancel(); service.Wait() }()

			for _, account := range []string{f.ids["alice"], f.ids["outlook"]} {
				if token, err := service.GetOAuthTokenForUser(t.Context(), "alice", account); err != nil || token != "fresh" {
					t.Fatalf("token %q, %v", token, err)
				}
				var client, app string
				if err := f.system.Read().QueryRow(`SELECT client_id,provider_app FROM gofer_mailbox_credentials WHERE account_id=?`, account).Scan(&client, &app); err != nil || client != build.client || app != "" {
					t.Fatalf("client_id %q, provider_app %q, %v", client, app, err)
				}
			}
			if refreshes.Load() != 2 {
				t.Fatalf("%d refreshes", refreshes.Load())
			}
			var tables int
			if err := f.system.Read().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('gofer_instance_provider_apps','instance_imports','instance_removed_subjects')`).Scan(&tables); err != nil || tables != 3 {
				t.Fatalf("instance tables %d, %v", tables, err)
			}
		})
	}
}
