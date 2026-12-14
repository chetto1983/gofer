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
	"github.com/cristianadrielbraun/gofer/internal/storage"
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

type importAnswer struct {
	AccountID string `json:"account_id"`
	Status    string `json:"status"`
	Error     string `json:"error"`
}

func (f *instanceFixture) importAccount(subject, body string) (int, importAnswer) {
	f.t.Helper()
	response := f.send(http.MethodPost, "/instance/users/"+subject+"/imports", instanceSecret, body)
	var answer importAnswer
	if response.Code != http.StatusNoContent {
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			f.t.Fatalf("import answer %d is not JSON: %q", response.Code, response.Body.String())
		}
	}
	return response.Code, answer
}

func gmailImport(source, refresh string) string {
	return fmt.Sprintf(`{"source_id":%q,"provider":"gmail","email":"","display_name":"Alex at work","oauth":{"refresh_token":%q}}`, source, refresh)
}

func imapImport(source string) string {
	return fmt.Sprintf(`{"source_id":%q,"provider":"imap","email":"sam@example.net","display_name":"Sam","imap":{"imap_host":"127.0.0.1","imap_port":1,"imap_tls":"tls","smtp_host":"127.0.0.1","smtp_port":1,"smtp_tls":"tls","username":"sam@example.net","password":"imap-password-sentinel"}}`, source)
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

func (f *instanceFixture) accountIDs(owner string) []string {
	f.t.Helper()
	var ids []string
	if err := f.app.storage.routing.WithUser(f.t.Context(), owner, func(db *storage.DB) error {
		accounts, err := db.GetAccounts(f.t.Context(), owner)
		for _, account := range accounts {
			// The first page view makes the person's Local folders account.
			if account.Provider != providers.ProviderLocal {
				ids = append(ids, account.ID)
			}
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return ids
}

func (f *instanceFixture) credentialRevision(account string) (revision int, client string) {
	f.t.Helper()
	if err := f.app.storage.central.Read().QueryRow(`SELECT revision,client_id FROM gofer_mailbox_credentials WHERE account_id=?`, account).Scan(&revision, &client); err != nil {
		f.t.Fatal(err)
	}
	return revision, client
}

func (f *instanceFixture) ledgerRows(subject string) int {
	f.t.Helper()
	var rows int
	if err := f.app.storage.central.Read().QueryRow(`SELECT count(*) FROM instance_imports WHERE subject=?`, subject).Scan(&rows); err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func TestInstanceRoutesOffWithoutSecret(t *testing.T) {
	f := newInstanceFixture(t, "")
	for _, secret := range []string{"", "anything"} {
		if response := f.send(http.MethodPut, "/instance/providers/google", secret, `{"client_id":"c","client_secret":"s","tenant":""}`); response.Code != http.StatusNotFound {
			t.Errorf("PUT with secret %q = %d", secret, response.Code)
		}
		if response := f.send(http.MethodPost, "/instance/users/"+edgeAlex+"/imports", secret, gmailImport("a", "r")); response.Code != http.StatusNotFound {
			t.Errorf("import with secret %q = %d", secret, response.Code)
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
		if response := f.send(http.MethodPost, "/instance/users/"+edgeAlex+"/imports", secret, gmailImport("a", "r")); response.Code != http.StatusUnauthorized {
			t.Errorf("import with secret %q = %d", secret, response.Code)
		}
		response = f.send(http.MethodDelete, "/instance/users/"+edgeAlex, secret, "")
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"unauthorized"`) {
			t.Errorf("DELETE with secret %q = %d %q", secret, response.Code, response.Body.String())
		}
	}
	if f.google.tokenCalls() != 0 || f.ledgerRows(edgeAlex) != 0 {
		t.Fatal("a refused import reached Google or the ledger")
	}
	// Edge mode lets through only the three routes, by method and path: the
	// rest of /instance/ still needs the edge's assertion.
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, "/instance/providers/google"},
		{http.MethodPost, "/instance/providers/google"},
		{http.MethodPut, "/instance/providers/google/extra"},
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
		location, err := f.app.credentials.AccountAuthorizationURL(providers.ProviderGmail, "state", "https://localhost/MailClient", "", false)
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

func TestImportCreatesUserAndAccount(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	code, answer := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	if code != http.StatusCreated || answer.Status != "imported" || answer.AccountID == "" {
		t.Fatalf("import = %d %+v", code, answer)
	}
	if f.google.tokenCalls() != 1 || f.google.clients[0] != "client-one" {
		t.Fatalf("redeemed %d times with %v", f.google.tokenCalls(), f.google.clients)
	}
	// The person's later sign-in through the edge reaches the same user.
	page := edgeRequest{host: "10.0.0.5", path: "/MailClient/settings/accounts", assertion: f.issuer.Token(t, edgeAlex, edgeAudience)}.send(f.served)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "alex@example.com") {
		t.Fatalf("the person's accounts page = %d, shows the import: %v", page.Code, strings.Contains(page.Body.String(), "alex@example.com"))
	}
	owner := f.owner(edgeAlex)
	if ids := f.accountIDs(owner); len(ids) != 1 || ids[0] != answer.AccountID {
		t.Fatalf("accounts %v, imported %s", ids, answer.AccountID)
	}
	// The first sync gets the access token the import redeemed, without
	// asking Google again.
	token, err := f.app.credentials.GetOAuthTokenForUser(t.Context(), owner, answer.AccountID)
	if err != nil || token != "access-1" || f.google.tokenCalls() != 1 {
		t.Fatalf("sync token = %q %v after %d redeems", token, err, f.google.tokenCalls())
	}
	if _, client := f.credentialRevision(answer.AccountID); client != "client-one" {
		t.Fatalf("credential client = %q", client)
	}
	// The grant's refresh token is the one pushed, since Google sends none back.
	refreshed, err := f.app.credentials.RefreshOAuthTokenForUser(t.Context(), owner, answer.AccountID)
	if err != nil || refreshed != "access-2" {
		t.Fatalf("refresh = %q %v", refreshed, err)
	}

	code, answer = f.importAccount(edgeSam, imapImport("imap-1"))
	if code != http.StatusCreated || answer.Status != "imported" {
		t.Fatalf("IMAP import = %d %+v", code, answer)
	}
	if ids := f.accountIDs(f.owner(edgeSam)); len(ids) != 1 || ids[0] != answer.AccountID {
		t.Fatalf("Sam's accounts %v", ids)
	}
}

func TestImportIsIdempotentByLedger(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	_, first := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	revision, _ := f.credentialRevision(first.AccountID)
	code, again := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	if code != http.StatusOK || again.Status != "already-imported" || again.AccountID != first.AccountID {
		t.Fatalf("second import = %d %+v", code, again)
	}
	if after, _ := f.credentialRevision(first.AccountID); after != revision || f.google.tokenCalls() != 1 {
		t.Fatalf("rerun touched the credential (revision %d to %d) or Google (%d redeems)", revision, after, f.google.tokenCalls())
	}

	// A run that stopped after the account but before the ledger is finished
	// by the next, with no second account.
	for subject, body := range map[string]string{edgeAlex: gmailImport("google-1", "pim-refresh"), edgeSam: imapImport("imap-1")} {
		if subject == edgeSam {
			if code, _ := f.importAccount(subject, body); code != http.StatusCreated {
				t.Fatalf("IMAP import = %d", code)
			}
		}
		if _, err := f.app.storage.central.Write().Exec(`DELETE FROM instance_imports WHERE subject=?`, subject); err != nil {
			t.Fatal(err)
		}
		f.restart()
		code, answer := f.importAccount(subject, body)
		if ids := f.accountIDs(f.owner(subject)); code != http.StatusCreated || len(ids) != 1 || ids[0] != answer.AccountID || f.ledgerRows(subject) != 1 {
			t.Fatalf("%s rerun after a crash = %d %+v, accounts %v", subject, code, answer, ids)
		}
	}

	// Two identical imports at once end with one account and one ledger row.
	const racer = "5c1f0e7a-0000-4000-8000-0000000000a3"
	statuses := make(chan int, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			code, _ := f.importAccount(racer, gmailImport("google-race", "race-refresh"))
			statuses <- code
		})
	}
	wg.Wait()
	close(statuses)
	seen := map[int]int{}
	for code := range statuses {
		seen[code]++
	}
	if seen[http.StatusCreated] != 1 || seen[http.StatusOK] != 1 || len(f.accountIDs(f.owner(racer))) != 1 || f.ledgerRows(racer) != 1 {
		t.Fatalf("racing imports answered %v", seen)
	}
}

func TestImportAfterDeleteDoesNotResurrect(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	_, first := f.importAccount(edgeSam, imapImport("imap-1"))
	owner := f.owner(edgeSam)
	if err := f.accounts().DeleteAccount(t.Context(), owner, first.AccountID, f.app.imap.Cleanup); err != nil {
		t.Fatal(err)
	}
	code, again := f.importAccount(edgeSam, imapImport("imap-1"))
	if code != http.StatusOK || again.Status != "already-imported" || len(f.accountIDs(owner)) != 0 {
		t.Fatalf("import after delete = %d %+v, accounts %v", code, again, f.accountIDs(owner))
	}
}

func TestImportAdoptsAccountLinkedFirstInGofer(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	owner := f.owner(edgeAlex)
	linked, err := f.accounts().CreateAccount(t.Context(), owner, providers.GmailAccountRequest("Alex@Example.com", "Alex", "google-sub-1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.credentials.UpsertForUser(t.Context(), owner, linked.ID, providers.OAuthGoogle, "google-sub-1", "own-access", "own-refresh", "Bearer", nil, "https://mail.google.com/"); err != nil {
		t.Fatal(err)
	}
	revision, _ := f.credentialRevision(linked.ID)
	code, answer := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	if code != http.StatusCreated || answer.AccountID != linked.ID {
		t.Fatalf("import = %d %+v, linked %s", code, answer, linked.ID)
	}
	if ids := f.accountIDs(owner); len(ids) != 1 {
		t.Fatalf("accounts %v", ids)
	}
	if after, _ := f.credentialRevision(linked.ID); after != revision {
		t.Fatal("the import replaced the grant the person gave Gofer")
	}
}

func TestImportWithoutProviderAppIs409(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	if code, answer := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh")); code != http.StatusConflict || answer.Error != "provider-app-missing" {
		t.Fatalf("import with no app = %d %+v", code, answer)
	}
	for _, provider := range []string{"microsoft365", "outlook.com"} {
		body := fmt.Sprintf(`{"source_id":"ms-1","provider":%q,"email":"","display_name":"","oauth":{"refresh_token":"ms-refresh"}}`, provider)
		if code, answer := f.importAccount(edgeAlex, body); code != http.StatusConflict || answer.Error != "provider-app-missing" {
			t.Fatalf("%s import = %d %+v", provider, code, answer)
		}
	}
	var users int
	if err := f.app.storage.central.Read().QueryRow(`SELECT count(*) FROM auth_identities WHERE subject=?`, edgeAlex).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 0 || f.google.tokenCalls() != 0 {
		t.Fatalf("refused imports made %d people and called Google %d times", users, f.google.tokenCalls())
	}
	f.putGoogle("client-one")
	if code, answer := f.importAccount(edgeAlex, gmailImport("google-1", "refused-refresh")); code != http.StatusBadGateway || answer.Error != "invalid_grant" {
		t.Fatalf("refused redeem = %d %+v", code, answer)
	}
	if f.ledgerRows(edgeAlex) != 0 || f.google.redeems != 0 {
		t.Fatal("a failed import left a ledger row or a redeemed grant")
	}
	f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	if ids := f.accountIDs(f.owner(edgeAlex)); len(ids) != 1 {
		t.Fatalf("the import after the failures made %v", ids)
	}
}

func TestImportRejectsBothOrNeitherAuth(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	imap := `{"imap_host":"127.0.0.1","imap_port":1,"imap_tls":"tls","smtp_host":"127.0.0.1","smtp_port":1,"smtp_tls":"tls","username":"u","password":"p"}`
	for name, body := range map[string]string{
		"both":           `{"source_id":"x","provider":"gmail","email":"a@example.com","display_name":"","oauth":{"refresh_token":"r"},"imap":` + imap + `}`,
		"neither":        `{"source_id":"x","provider":"gmail","email":"a@example.com","display_name":""}`,
		"imap as gmail":  `{"source_id":"x","provider":"imap","email":"a@example.com","display_name":"","oauth":{"refresh_token":"r"}}`,
		"gmail as imap":  `{"source_id":"x","provider":"gmail","email":"a@example.com","display_name":"","imap":` + imap + `}`,
		"no source":      `{"source_id":"","provider":"gmail","email":"","display_name":"","oauth":{"refresh_token":"r"}}`,
		"empty token":    `{"source_id":"x","provider":"gmail","email":"","display_name":"","oauth":{"refresh_token":""}}`,
		"unknown kind":   `{"source_id":"x","provider":"yahoo","email":"","display_name":"","oauth":{"refresh_token":"r"}}`,
		"unknown field":  `{"source_id":"x","provider":"gmail","email":"","display_name":"","oauth":{"refresh_token":"r"},"tenant":"t"}`,
		"imap no @":      `{"source_id":"x","provider":"imap","email":"nobody","display_name":"","imap":` + imap + `}`,
		"not json":       `{"source_id":`,
		"over the limit": `{"source_id":"x","provider":"gmail","email":"","display_name":"` + strings.Repeat("x", 70<<10) + `","oauth":{"refresh_token":"r"}}`,
	} {
		if code, _ := f.importAccount(edgeAlex, body); code != http.StatusBadRequest {
			t.Errorf("%s = %d", name, code)
		}
	}
	for _, subject := range []string{"alex", "5C1F0E7A-0000-4000-8000-0000000000A1", "{" + edgeAlex + "}"} {
		if code, _ := f.importAccount(subject, gmailImport("x", "r")); code != http.StatusBadRequest {
			t.Errorf("subject %q = %d", subject, code)
		}
	}
	if f.google.tokenCalls() != 0 || f.ledgerRows(edgeAlex) != 0 {
		t.Fatal("a refused body reached Google or the ledger")
	}
}

func TestGrantFromEarlierClientNeedsRelink(t *testing.T) {
	f := newInstanceFixture(t, instanceSecret)
	f.putGoogle("client-one")
	_, answer := f.importAccount(edgeAlex, gmailImport("google-1", "pim-refresh"))
	owner := f.owner(edgeAlex)
	f.putGoogle("client-two")
	calls := f.google.tokenCalls()
	_, err := f.app.credentials.RefreshOAuthTokenForUser(t.Context(), owner, answer.AccountID)
	if !errors.Is(err, mailauth.ErrMailboxNeedsRelink) || f.google.tokenCalls() != calls {
		t.Fatalf("refresh of an earlier client's grant = %v, %d calls to Google", err, f.google.tokenCalls()-calls)
	}
	// A grant from before the client was recorded is not judged by it.
	if _, err := f.app.storage.central.Write().Exec(`UPDATE gofer_mailbox_credentials SET client_id='' WHERE account_id=?`, answer.AccountID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := f.app.credentials.RefreshOAuthTokenForUser(ctx, owner, answer.AccountID); err != nil {
		t.Fatalf("refresh of an unrecorded grant = %v", err)
	}
}
