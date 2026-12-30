package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/handler/mcptest"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// The instance routes as the host calls them: the Compose name, under the
// base path, behind the edge, with the shared secret.

const (
	instanceSecret = "instance-secret-for-tests"
	instanceHost   = "aura-gofer:8090"
)

// fakeGoogle answers Google's token endpoint, Gmail's API and Calendar's
// calendar list in place of Google, and records what Gofer sent them.
// calendarStatus, when set, is the calendar list's answer instead of the list.
type fakeGoogle struct {
	mu             sync.Mutex
	redeems        int
	clients        []string
	gmailAuth      []string
	other          []string
	calendarLists  int
	calendarStatus int
	calendarAuth   string
	// microsoft, when set, answers Microsoft's hosts.
	microsoft http.RoundTripper
}

// pimGoogleScopes is the grant the PIM holds, measured on the VM 2026-12-11.
const pimGoogleScopes = "https://www.googleapis.com/auth/gmail.readonly https://www.googleapis.com/auth/gmail.send https://www.googleapis.com/auth/gmail.compose https://www.googleapis.com/auth/gmail.modify https://www.googleapis.com/auth/calendar.readonly https://www.googleapis.com/auth/calendar.events https://www.googleapis.com/auth/contacts"

func (g *fakeGoogle) RoundTrip(r *http.Request) (*http.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	answer := func(status int, body any) (*http.Response, error) {
		payload, _ := json.Marshal(body)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(payload)), Request: r}, nil
	}
	switch {
	case g.microsoft != nil && (r.URL.Host == "login.microsoftonline.com" || r.URL.Host == "graph.microsoft.com"):
		return g.microsoft.RoundTrip(r)
	case r.URL.Host == "oauth2.googleapis.com" && r.URL.Path == "/token":
		_ = r.ParseForm()
		client := r.Form.Get("client_id")
		if client == "" {
			client, _, _ = r.BasicAuth()
		}
		g.clients = append(g.clients, client)
		if r.Form.Get("refresh_token") == "refused-refresh" {
			return answer(http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "refresh-refused-detail"})
		}
		g.redeems++
		return answer(http.StatusOK, map[string]any{"access_token": fmt.Sprintf("access-%d", g.redeems), "token_type": "Bearer", "expires_in": 3600, "scope": pimGoogleScopes})
	case r.URL.Host == "www.googleapis.com" && r.URL.Path == "/calendar/v3/users/me/calendarList":
		g.calendarLists++
		g.calendarAuth = r.Header.Get("Authorization")
		if g.calendarStatus != 0 {
			return answer(g.calendarStatus, map[string]any{"error": map[string]any{"code": g.calendarStatus}})
		}
		return answer(http.StatusOK, map[string]any{"items": []map[string]any{
			{"id": "alex-primary", "summary": "Alex", "primary": true, "accessRole": "owner"},
			{"id": "team", "summary": "Team", "accessRole": "reader"},
		}})
	case r.URL.Host == "www.googleapis.com" && strings.HasPrefix(r.URL.Path, "/calendar/v3/calendars/"):
		return answer(http.StatusOK, map[string]any{"items": []any{}})
	case r.URL.Host == "gmail.googleapis.com" && r.URL.Path == "/gmail/v1/users/me/profile":
		return answer(http.StatusOK, map[string]any{"emailAddress": "alex@example.com", "messagesTotal": 1})
	case r.URL.Host == "gmail.googleapis.com":
		g.gmailAuth = append(g.gmailAuth, r.Header.Get("Authorization"))
		return answer(http.StatusNotFound, map[string]string{})
	default:
		g.other = append(g.other, r.URL.Host)
		return answer(http.StatusNotFound, map[string]string{})
	}
}

func (g *fakeGoogle) tokenCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.clients)
}

type instanceFixture struct {
	t      *testing.T
	issuer *mcptest.Issuer
	path   string
	app    *managedApplication
	served http.Handler
	google *fakeGoogle
}

func newInstanceFixture(t *testing.T, secret string) *instanceFixture {
	t.Helper()
	issuer := edgeEnvironment(t)
	t.Setenv("GOFER_ADMIN_SECRET", secret)
	google := &fakeGoogle{}
	t.Cleanup(netguard.UseAPITransportForTests(google))
	t.Cleanup(netguard.UseTransportForTests(google))
	f := &instanceFixture{t: t, issuer: issuer, path: filepath.Join(t.TempDir(), "central.db"), google: google}
	f.open()
	return f
}

func (f *instanceFixture) open() {
	f.app = openEdgeApplication(f.t, f.path)
	f.served = withHealth(f.app, f.app.ready)
}

func (f *instanceFixture) restart() {
	if err := f.app.Close(); err != nil {
		f.t.Fatal(err)
	}
	f.open()
}

func (f *instanceFixture) send(method, path, secret, body string, header ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://"+instanceHost+"/MailClient"+path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if secret != "" {
		request.Header.Set("X-Gofer-Admin-Secret", secret)
	}
	for i := 0; i+1 < len(header); i += 2 {
		request.Header.Set(header[i], header[i+1])
	}
	response := httptest.NewRecorder()
	f.served.ServeHTTP(response, request)
	return response
}

func (f *instanceFixture) putGoogle(client string) {
	f.t.Helper()
	body := fmt.Sprintf(`{"client_id":%q,"client_secret":"secret-of-%s","tenant":""}`, client, client)
	if response := f.send(http.MethodPut, "/instance/providers/google", instanceSecret, body); response.Code != http.StatusNoContent {
		f.t.Fatalf("PUT google = %d %s", response.Code, response.Body.String())
	}
}

func (f *instanceFixture) owner(subject string) string {
	f.t.Helper()
	user, err := f.app.auth.EnsureExternalUser(f.t.Context(), f.issuer.Issuer, subject)
	if err != nil {
		f.t.Fatal(err)
	}
	return user.ID
}

func (f *instanceFixture) accounts() *config.UserAccountStore {
	f.t.Helper()
	accounts, err := config.NewUserAccountStore(f.app.storage.routing, f.app.storage.key)
	if err != nil {
		f.t.Fatal(err)
	}
	return accounts
}

func TestInstanceRoutesOffWithoutSecret(t *testing.T) {
	f := newInstanceFixture(t, "")
	for _, secret := range []string{"", "anything"} {
		if response := f.send(http.MethodPut, "/instance/providers/google", secret, `{"client_id":"c","client_secret":"s","tenant":""}`); response.Code != http.StatusNotFound {
			t.Errorf("PUT with secret %q = %d", secret, response.Code)
		}
		if response := f.send(http.MethodPost, "/instance/users/"+edgeAlex+"/imports", secret, "{}"); response.Code != http.StatusUnauthorized {
			t.Errorf("the retired import route with secret %q = %d", secret, response.Code)
		}
		if response := f.send(http.MethodDelete, "/instance/users/"+edgeAlex, secret, ""); response.Code != http.StatusNotFound {
			t.Errorf("DELETE with secret %q = %d", secret, response.Code)
		}
	}
	if f.app.flows.HasGoogleOAuth() {
		t.Fatal("a route that is off stored an app")
	}
}

func TestInstanceRoutesRefuseWrongSecret(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	for _, secret := range []string{"", "wrong", instanceSecret + "x", strings.ToUpper(instanceSecret)} {
		response := f.send(http.MethodPut, "/instance/providers/google", secret, `{"client_id":"c","client_secret":"s","tenant":""}`)
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"unauthorized"`) {
			t.Errorf("PUT with secret %q = %d %q", secret, response.Code, response.Body.String())
		}
		response = f.send(http.MethodDelete, "/instance/users/"+edgeAlex, secret, "")
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"unauthorized"`) {
			t.Errorf("DELETE with secret %q = %d %q", secret, response.Code, response.Body.String())
		}
	}
	if f.google.tokenCalls() != 0 {
		t.Fatal("a refused request reached Google")
	}
	// Edge mode lets through only the two routes, by method and path: the
	// rest of /instance/ still needs the edge's assertion.
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, "/instance/providers/google"},
		{http.MethodPost, "/instance/providers/google"},
		{http.MethodPut, "/instance/providers/google/extra"},
		{http.MethodPost, "/instance/users/" + edgeAlex + "/imports"},
		{http.MethodPost, "/instance/users/" + edgeAlex + "/imports/x"},
		{http.MethodPost, "/instance/users/../users/" + edgeAlex + "/imports"},
		{http.MethodDelete, "/instance/users/" + edgeAlex + "/imports"},
		{http.MethodDelete, "/instance/users/"},
		{http.MethodGet, "/instance/users/" + edgeAlex},
		{http.MethodGet, "/instance/"},
	} {
		response := f.send(probe.method, probe.path, instanceSecret, "{}")
		if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), `"unauthorized"`) {
			t.Errorf("%s %s = %d %q, want the edge's own refusal", probe.method, probe.path, response.Code, response.Body.String())
		}
	}
	// A browser's request from another site never reaches them.
	if response := f.send(http.MethodPut, "/instance/providers/google", instanceSecret, `{"client_id":"c","client_secret":"s","tenant":""}`, "Sec-Fetch-Site", "cross-site"); response.Code != http.StatusForbidden {
		t.Errorf("cross-site PUT = %d", response.Code)
	}
	// Nor does a Host the deployment did not name.
	request := httptest.NewRequest(http.MethodPut, "http://evil.example/MailClient/instance/providers/google", strings.NewReader("{}"))
	request.Header.Set("X-Gofer-Admin-Secret", instanceSecret)
	response := httptest.NewRecorder()
	f.served.ServeHTTP(response, request)
	if response.Code != http.StatusMisdirectedRequest {
		t.Errorf("PUT on a foreign host = %d", response.Code)
	}
}

func TestInstanceProvidersPutIsHot(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	if f.app.flows.HasGoogleOAuth() {
		t.Fatal("Gmail is on before any app was pushed")
	}
	authorize := func() string {
		location, err := f.app.credentials.AccountAuthorizationURL(providers.ProviderGmail, "state", "https://localhost/MailClient", "", false, false)
		if err != nil {
			t.Fatal(err)
		}
		return location
	}
	f.putGoogle("client-one")
	if location := authorize(); !strings.Contains(location, "client_id=client-one") {
		t.Fatalf("authorize after the first push = %s", location)
	}
	f.putGoogle("client-two")
	if location := authorize(); !strings.Contains(location, "client_id=client-two") {
		t.Fatalf("authorize after the second push, with no restart = %s", location)
	}
	var sealed []byte
	if err := f.app.storage.central.Read().QueryRow(`SELECT client_secret_ciphertext FROM gofer_instance_provider_apps WHERE provider='google'`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if len(sealed) == 0 || bytes.Contains(sealed, []byte("secret-of-client-two")) {
		t.Fatalf("stored secret is not sealed: %q", sealed)
	}
	for provider, body := range map[string]string{
		"microsoft365": `{"client_id":"ms-client","client_secret":"","tenant":"contoso.example"}`,
		"outlook.com":  `{"client_id":"ms-client","client_secret":"","tenant":"consumers"}`,
	} {
		if response := f.send(http.MethodPut, "/instance/providers/"+provider, instanceSecret, body); response.Code != http.StatusNoContent {
			t.Errorf("PUT %s = %d %s", provider, response.Code, response.Body.String())
		}
	}
	for provider, body := range map[string]string{
		"google":       `{"client_id":"c","client_secret":"","tenant":""}`,
		"outlook.com":  `{"client_id":"c","client_secret":"","tenant":"common"}`,
		"microsoft365": `{"client_id":"c","client_secret":"","tenant":""}`,
		"yahoo":        `{"client_id":"c","client_secret":"s","tenant":""}`,
		"google ":      `{"client_id":"c","client_secret":"s","tenant":"","extra":1}`,
	} {
		if response := f.send(http.MethodPut, "/instance/providers/"+strings.TrimSpace(provider), instanceSecret, body); response.Code != http.StatusBadRequest {
			t.Errorf("PUT %s %s = %d", provider, body, response.Code)
		}
	}
	for _, body := range []string{`not json`, `{"client_id":"c"} {"client_id":"d"}`, `{"client_id":"` + strings.Repeat("x", 70<<10) + `"}`} {
		if response := f.send(http.MethodPut, "/instance/providers/google", instanceSecret, body); response.Code != http.StatusBadRequest {
			t.Errorf("PUT %.40s = %d", body, response.Code)
		}
	}
	if location := authorize(); !strings.Contains(location, "client_id=client-two") {
		t.Fatalf("a refused PUT changed the app: %s", location)
	}
	f.restart()
	if location := authorize(); !strings.Contains(location, "client_id=client-two") {
		t.Fatalf("authorize after a restart = %s", location)
	}
}

func TestGrantFromEarlierClientNeedsRelink(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	owner := f.owner(edgeAlex)
	account, err := f.accounts().CreateAccount(t.Context(), owner, providers.GmailAccountRequest("alex@example.com", "Alex", "google-sub-1"))
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(-time.Hour)
	if err := f.app.credentials.UpsertForUser(t.Context(), owner, account.ID, providers.OAuthGoogle, "google-sub-1", "access-1", "pim-refresh", "Bearer", &expires, pimGoogleScopes); err != nil {
		t.Fatal(err)
	}
	f.putGoogle("client-two")
	calls := f.google.tokenCalls()
	_, err = f.app.credentials.RefreshOAuthTokenForUser(t.Context(), owner, account.ID)
	if !errors.Is(err, mailauth.ErrMailboxNeedsRelink) || f.google.tokenCalls() != calls {
		t.Fatalf("refresh of an earlier client's grant = %v, %d calls to Google", err, f.google.tokenCalls()-calls)
	}
	// A grant from before the client was recorded is not judged by it.
	if _, err := f.app.storage.central.Write().Exec(`UPDATE gofer_mailbox_credentials SET client_id='' WHERE account_id=?`, account.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := f.app.credentials.RefreshOAuthTokenForUser(ctx, owner, account.ID); err != nil {
		t.Fatalf("refresh of an unrecorded grant = %v", err)
	}
}
