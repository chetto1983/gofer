package mailauth

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
)

// A system database from the build before the instance routes has credentials
// without client_id and none of the instance tables. Opening it adds them and
// keeps the rows, and the grants keep refreshing: a credential that never
// recorded its client is never judged by it.
func TestCredentialsFromBeforeClientIDKeepRefreshing(t *testing.T) {
	var refreshes atomic.Int32
	f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refreshes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fresh","token_type":"Bearer","expires_in":3600}`))
	}))
	f.grant(t, "alice", "stale", "refresh", true, "")
	for _, statement := range []string{
		`ALTER TABLE gofer_mailbox_credentials DROP COLUMN client_id`,
		`DROP TABLE gofer_instance_provider_apps`,
		`DROP TABLE instance_imports`,
	} {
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

	if token, err := service.GetOAuthTokenForUser(t.Context(), "alice", f.ids["alice"]); err != nil || token != "fresh" || refreshes.Load() != 1 {
		t.Fatalf("token %q, %v after %d refreshes", token, err, refreshes.Load())
	}
	var client string
	if err := f.system.Read().QueryRow(`SELECT client_id FROM gofer_mailbox_credentials WHERE account_id=?`, f.ids["alice"]).Scan(&client); err != nil || client != "" {
		t.Fatalf("client_id %q, %v", client, err)
	}
	var tables int
	if err := f.system.Read().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('gofer_instance_provider_apps','instance_imports')`).Scan(&tables); err != nil || tables != 2 {
		t.Fatalf("instance tables %d, %v", tables, err)
	}
}
