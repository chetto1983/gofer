package server

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A Gmail account imported with the PIM's grant reads, sends and moves its
// mail, but Google refuses a delete for good without https://mail.google.com/.
// That refusal, and only it, asks the person for mail access; the consent
// runs in a tab of its own, and Retry then deletes with the new grant.

// measuredScopeRefusal is Google's answer to a permanent delete made with the
// PIM's grant, measured on the lab VM 2026-12-11.
const measuredScopeRefusal = `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","errors":[{"message":"Insufficient Permission","domain":"global","reason":"insufficientPermissions"}],"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT","domain":"googleapis.com","metadata":{"method":"caribou.api.proto.MailboxService.BatchDeleteMessages","service":"gmail.googleapis.com"}}]}}`

const (
	mailAccessHost  = "10.0.0.5"
	googleAlexSub   = "google-sub-alex"
	consentWithMail = "consent-with-mail"
	consentUnticked = "consent-unticked"
	// consentAsAnother is a full consent given from another Google account
	// the browser is signed in to.
	consentAsAnother = "consent-as-another"
	anotherAccess    = "another-access"
)

// mailAccessGoogle mints the tokens Google's consent gives, names the
// account they belong to, and answers Gmail's deletes as Google does: a token
// without mail access is refused. Everything else goes to fakeGoogle.
type mailAccessGoogle struct {
	*fakeGoogle
	mu         sync.Mutex
	mailTokens map[string]bool
	deletedBy  []string
	refusals   int
	flagged    int
}

func respond(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func (g *mailAccessGoogle) RoundTrip(r *http.Request) (*http.Response, error) {
	path := r.URL.Path
	switch {
	case r.URL.Host == "oauth2.googleapis.com" && path == "/token":
		raw, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(raw))
		if form.Get("grant_type") != "authorization_code" {
			r.Body = io.NopCloser(bytes.NewReader(raw))
			return g.fakeGoogle.RoundTrip(r)
		}
		access, scopes := "narrow-access", pimGoogleScopes+" openid email profile"
		if code := form.Get("code"); code == consentWithMail || code == consentAsAnother {
			access, scopes = "mail-access", scopes+" https://mail.google.com/"
			if code == consentAsAnother {
				access = anotherAccess
			}
			g.mu.Lock()
			g.mailTokens[access] = true
			g.mu.Unlock()
		}
		return respond(r, http.StatusOK, `{"access_token":"`+access+`","refresh_token":"`+access+`-refresh","token_type":"Bearer","expires_in":3600,"scope":"`+scopes+`"}`), nil
	case r.URL.Host == "openidconnect.googleapis.com" && path == "/v1/userinfo":
		if r.Header.Get("Authorization") == "Bearer "+anotherAccess {
			return respond(r, http.StatusOK, `{"sub":"google-sub-robin","email":"robin@example.com","name":"Robin"}`), nil
		}
		return respond(r, http.StatusOK, `{"sub":"`+googleAlexSub+`","email":"Alex@Example.com","name":"Alex"}`), nil
	case r.URL.Host == "gmail.googleapis.com" && (path == "/gmail/v1/users/me/messages/batchDelete" || r.Method == http.MethodDelete && strings.HasPrefix(path, "/gmail/v1/users/me/messages/")):
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		g.mu.Lock()
		defer g.mu.Unlock()
		if !g.mailTokens[token] {
			g.refusals++
			return respond(r, http.StatusForbidden, measuredScopeRefusal), nil
		}
		g.deletedBy = append(g.deletedBy, token)
		return respond(r, http.StatusNoContent, ""), nil
	case r.URL.Host == "gmail.googleapis.com" && path == "/gmail/v1/users/me/messages/batchModify":
		g.mu.Lock()
		g.flagged++
		g.mu.Unlock()
		return respond(r, http.StatusNoContent, ""), nil
	}
	return g.fakeGoogle.RoundTrip(r)
}

func (g *mailAccessGoogle) counts() (refusals, flagged int, deletedBy []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refusals, g.flagged, append([]string(nil), g.deletedBy...)
}

type mailAccessFixture struct {
	*instanceFixture
	google         *mailAccessGoogle
	owner, account string
	cookie         *http.Cookie
}

// newMailAccessFixture makes Alex's Gmail account as the retired instance
// import left it, placeholder subject and narrow grant, and stores two of
// its messages as Gmail's sync would: one in the Trash, one in the Inbox.
// The sync itself stays off, so only queued changes reach Gmail.
func newMailAccessFixture(t *testing.T) *mailAccessFixture {
	t.Helper()
	f := newInstanceFixture(t, instanceSecret)
	google := &mailAccessGoogle{fakeGoogle: f.google, mailTokens: map[string]bool{}}
	t.Cleanup(netguard.UseAPITransportForTests(google))
	t.Cleanup(netguard.UseTransportForTests(google))
	f.putGoogle("client-one")
	owner := f.owner(edgeAlex)
	account, err := f.accounts().CreateAccount(t.Context(), owner, providers.GmailAccountRequest("alex@example.com", "Alex at work", "aura-import:google-1"))
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if err := f.app.credentials.UpsertForUser(t.Context(), owner, account.ID, providers.OAuthGoogle, "aura-import:google-1", "access-1", "pim-refresh", "Bearer", &expires, pimGoogleScopes); err != nil {
		t.Fatal(err)
	}
	m := &mailAccessFixture{instanceFixture: f, google: google, owner: owner, account: account.ID}
	m.exec(`UPDATE accounts SET email_sync_enabled=0 WHERE id=?`, m.account)
	for _, folder := range []struct{ remote, role string }{{"INBOX", "inbox"}, {"TRASH", "trash"}} {
		m.exec(`INSERT INTO folders(id,account_id,remote_id,provider_remote_id,name,role) VALUES(?,?,?,?,?,?)`, m.account+"-"+folder.role, m.account, folder.remote, folder.remote, folder.remote, folder.role)
	}
	for id, folder := range map[int]string{1: "trash", 2: "inbox"} {
		remote := fmt.Sprintf("m%d", id)
		m.exec(`INSERT INTO messages(id,account_id,internet_message_id,thread_id,subject,from_email) VALUES(?,?,?,?,'[aura-misura] gofer-t5','sender@example.net')`, id, m.account, "<"+remote+"@example.net>", "thread-"+remote)
		m.exec(`INSERT INTO message_folder_state(message_id,folder_id,remote_uid,is_read,is_starred,is_deleted,remote_message_id) VALUES(?,?,1,0,0,0,?)`, id, m.account+"-"+folder, remote)
	}
	return m
}

func (m *mailAccessFixture) exec(query string, args ...any) {
	m.t.Helper()
	if err := m.app.storage.routing.WithUser(m.t.Context(), m.owner, func(db *storage.DB) error {
		_, err := db.Write().Exec(query, args...)
		return err
	}); err != nil {
		m.t.Fatal(err)
	}
}

// send is a request from Alex's browser in the cockpit, whose tabs share one
// session: the edge's assertion, the session cookie, the page's origin and
// its CSRF proof.
func (m *mailAccessFixture) send(method, target string, form url.Values) *httptest.ResponseRecorder {
	m.t.Helper()
	alex := m.issuer.Token(m.t, edgeAlex, edgeAudience)
	if m.cookie == nil {
		m.cookie = edgeSessionCookie(edgeRequest{host: mailAccessHost, path: "/MailClient/", assertion: alex}.send(m.served))
		if m.cookie == nil {
			m.t.Fatal("no session")
		}
	}
	cookie := m.cookie
	request := httptest.NewRequest(method, "http://"+mailAccessHost+"/MailClient"+target, strings.NewReader(form.Encode()))
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	request.Header.Set(edgeHeader, alex)
	request.Header.Set("Origin", "https://"+mailAccessHost)
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: cookie.Value})
	if method != http.MethodGet {
		path, _, _ := strings.Cut(target, "?")
		request.Header.Set(auth.CSRFHeaderName, csrfForMethod(m.t, m.app, cookie.Value, method, path))
	}
	response := httptest.NewRecorder()
	m.served.ServeHTTP(response, request)
	return response
}

// deleteMutation is the queued delete of message 1, or done when Gmail took it.
func (m *mailAccessFixture) deleteMutation() (id, status, lastError string, attempts int, done bool) {
	m.t.Helper()
	err := m.app.storage.routing.WithUser(m.t.Context(), m.owner, func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT id,status,COALESCE(last_error,''),attempt_count FROM message_mutations WHERE kind='delete' AND message_id=1`).Scan(&id, &status, &lastError, &attempts)
	})
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		m.t.Fatal(err)
	}
	return id, status, lastError, attempts, id == "" || status == storage.MessageMutationApplied
}

func (m *mailAccessFixture) deleteForGood() {
	m.t.Helper()
	if response := m.send(http.MethodDelete, "/api/messages/1?folder_id="+url.QueryEscape(m.account+"-trash"), nil); response.Code != http.StatusOK {
		m.t.Fatalf("delete for good = %d %s", response.Code, response.Body.String())
	}
	m.waitForRefusals(1)
}

func (m *mailAccessFixture) waitForRefusals(want int) {
	m.t.Helper()
	m.waitFor("Google's refusal recorded", func() bool {
		refusals, _, _ := m.google.counts()
		_, status, _, _, _ := m.deleteMutation()
		return refusals >= want && status == storage.MessageMutationFailed
	})
}

// grant runs the consent the button starts, in its tab, and returns where
// the tab lands. code says what the person allowed.
func (m *mailAccessFixture) grant(code string) *url.URL {
	m.t.Helper()
	form := url.Values{"flow_action": {"reconnect"}, "account_id": {m.account}, "provider": {"gmail"}, "email_address": {"stale@example.com"}, "oauth_tab": {"1"}, "return_to": {"/settings/operations"}}
	authorize := m.send(http.MethodPost, "/api/accounts/oauth2/authorize", form)
	google, err := url.Parse(authorize.Header().Get("Location"))
	if authorize.Code != http.StatusSeeOther || err != nil || google.Host != "accounts.google.com" {
		m.t.Fatalf("authorize = %d %q", authorize.Code, authorize.Header().Get("Location"))
	}
	// Google is hinted the account's own address, whatever the form says.
	if hint := google.Query().Get("login_hint"); !strings.EqualFold(hint, "alex@example.com") {
		m.t.Fatalf("login_hint = %q", hint)
	}
	if query := google.Query(); query.Get("include_granted_scopes") != "true" || !strings.Contains(query.Get("scope"), "https://mail.google.com/") {
		m.t.Fatalf("consent asks %q, include_granted_scopes=%q", query.Get("scope"), query.Get("include_granted_scopes"))
	}
	callback := m.send(http.MethodGet, "/auth/google/mailbox/callback?"+url.Values{"state": {google.Query().Get("state")}, "code": {code}}.Encode(), nil)
	landing, err := url.Parse(callback.Header().Get("Location"))
	if callback.Code != http.StatusSeeOther || err != nil {
		m.t.Fatalf("callback = %d %q", callback.Code, callback.Header().Get("Location"))
	}
	return landing
}

func (m *mailAccessFixture) retry(operation string) {
	m.t.Helper()
	if response := m.send(http.MethodPost, "/api/mail-operations/"+url.PathEscape("message_mutation:"+operation)+"/retry", url.Values{}); response.Code != http.StatusOK && response.Code != http.StatusConflict {
		m.t.Fatalf("retry = %d %s", response.Code, response.Body.String())
	}
}

func (m *mailAccessFixture) subject() string {
	m.t.Helper()
	var subject string
	if err := m.app.storage.routing.WithUser(m.t.Context(), m.owner, func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT provider_account_id FROM accounts WHERE id=?`, m.account).Scan(&subject)
	}); err != nil {
		m.t.Fatal(err)
	}
	return subject
}

// grantButtons counts the "Allow mail access" buttons of page, each a form
// that opens Google's consent for this account in a tab of its own.
func (m *mailAccessFixture) grantButtons(page string) int {
	m.t.Helper()
	body := m.send(http.MethodGet, page, nil).Body.String()
	forms := 0
	for _, form := range strings.Split(body, "<form")[1:] {
		form, _, _ = strings.Cut(form, "</form>")
		if !strings.Contains(form, "Allow mail access") {
			continue
		}
		forms++
		for _, want := range []string{`target="_blank"`, `name="oauth_tab" value="1"`, `name="account_id" value="` + m.account + `"`, `name="flow_action" value="reconnect"`, `action="/MailClient/api/accounts/oauth2/authorize"`} {
			if !strings.Contains(form, want) {
				m.t.Errorf("%s: the grant form lacks %s: %s", page, want, form)
			}
		}
	}
	return forms
}

func TestGmailScopeInsufficientNeedsPermission(t *testing.T) {
	m := newMailAccessFixture(t)
	m.deleteForGood()
	if operations := m.send(http.MethodGet, "/settings/operations/content", nil).Body.String(); !strings.Contains(operations, "Needs permission") {
		t.Fatalf("the refused delete does not read as needing permission: %s", operations)
	}
	if n := m.grantButtons("/settings/operations/content"); n != 1 {
		t.Fatalf("operations show %d grant buttons, want 1", n)
	}
	if n := m.grantButtons("/settings/accounts"); n != 1 {
		t.Fatalf("the account shows %d grant buttons, want 1", n)
	}
	// Nothing else of the account waits: no provider-wide back-off, and a
	// read change still reaches Gmail with the same grant.
	if until, err := m.app.storage.routing.ProviderRetryUntil(t.Context(), m.owner, m.account); err != nil || until.After(time.Now()) {
		t.Fatalf("provider retry deferred until %v (%v)", until, err)
	}
	if response := m.send(http.MethodPost, "/api/messages/2/read?state=read", url.Values{}); response.Code != http.StatusOK {
		t.Fatalf("mark read = %d %s", response.Code, response.Body.String())
	}
	m.waitFor("the read change sent", func() bool { _, flagged, _ := m.google.counts(); return flagged > 0 })
	if n := m.grantButtons("/"); n != 0 {
		t.Errorf("the mail page shows %d grant buttons", n)
	}
}

func TestMailAccessGrantLetsRetryDelete(t *testing.T) {
	m := newMailAccessFixture(t)
	m.deleteForGood()
	operation, _, _, attempts, _ := m.deleteMutation()

	// The person unticks mail access: the account is signed in again, and
	// the delete still needs permission after one more refusal, no more.
	landing := m.grant(consentUnticked)
	if landing.Path != "/MailClient/settings/accounts" || landing.Query().Get("oauth_tab") != "1" || landing.Query().Get("return") != "/settings/operations" {
		t.Fatalf("the consent tab lands on %s", landing)
	}
	if subject := m.subject(); subject != googleAlexSub {
		t.Fatalf("the imported account is still %q, not Google's own id", subject)
	}
	m.retry(operation)
	m.waitForRefusals(2)
	settle()
	if refusals, _, _ := m.google.counts(); refusals != 2 {
		t.Fatalf("Google asked %d times after one retry", refusals)
	}
	if _, status, lastError, now, _ := m.deleteMutation(); status != storage.MessageMutationFailed || now != attempts+1 || !strings.Contains(lastError, "ACCESS_TOKEN_SCOPE_INSUFFICIENT") {
		t.Fatalf("after the unticked consent the delete is %s after %d attempts: %q", status, now, lastError)
	}
	if n := m.grantButtons("/settings/operations/content"); n != 1 {
		t.Fatalf("operations show %d grant buttons after the unticked consent", n)
	}

	// The person allows it; two retries race, and Gmail deletes once with
	// the new grant. A retry that comes after the other one finished the
	// delete finds no operation left, so 404 is one of the race's outcomes.
	m.grant(consentWithMail)
	var racing sync.WaitGroup
	for range 2 {
		racing.Add(1)
		go func() {
			defer racing.Done()
			response := m.send(http.MethodPost, "/api/mail-operations/"+url.PathEscape("message_mutation:"+operation)+"/retry", url.Values{})
			if code := response.Code; code != http.StatusOK && code != http.StatusConflict && code != http.StatusNotFound {
				t.Errorf("racing retry = %d %s", code, response.Body.String())
			}
		}()
	}
	racing.Wait()
	m.waitFor("the delete done", func() bool { _, _, _, _, done := m.deleteMutation(); return done })
	if _, _, deletedBy := m.google.counts(); len(deletedBy) != 1 || deletedBy[0] != "mail-access" {
		t.Fatalf("Gmail deleted with %v", deletedBy)
	}
	if n := m.grantButtons("/settings/accounts"); n != 0 {
		t.Fatalf("the account still shows %d grant buttons", n)
	}
}

// An imported account has no Google id to check a sign-in against, so its
// address is what refuses a consent given from another Google account: the
// account keeps its grant, and the tab hands the frame the reason.
func TestMailAccessGrantRefusesAnotherGoogleAccount(t *testing.T) {
	m := newMailAccessFixture(t)
	m.deleteForGood()
	operation, _, _, _, _ := m.deleteMutation()
	placeholder := m.subject()

	landing := m.grant(consentAsAnother)
	if back := landing.Query().Get("return"); landing.Query().Get("oauth_tab") != "1" || back != "/settings/accounts?error=oauth_identity_mismatch" {
		t.Fatalf("the consent tab lands on %s", landing)
	}
	if page := m.send(http.MethodGet, strings.TrimPrefix(landing.String(), "/MailClient"), nil).Body.String(); !strings.Contains(page, `data-oauth-tab-return="/settings/accounts?error=oauth_identity_mismatch"`) {
		t.Fatalf("the landing does not hand the frame the reason: %s", page)
	}
	if subject := m.subject(); subject != placeholder {
		t.Fatalf("the account took %q from another Google account", subject)
	}
	m.retry(operation)
	m.waitForRefusals(2)
	if _, _, deletedBy := m.google.counts(); len(deletedBy) != 0 {
		t.Fatalf("Gmail deleted with another account's grant: %v", deletedBy)
	}
	if n := m.grantButtons("/settings/operations/content"); n != 1 {
		t.Fatalf("operations show %d grant buttons after the refused consent", n)
	}
}

func TestMailAccessGrantSurvivesARestart(t *testing.T) {
	m := newMailAccessFixture(t)
	m.deleteForGood()
	operation, _, _, _, _ := m.deleteMutation()
	m.grant(consentWithMail)
	m.restart()
	m.retry(operation)
	m.waitFor("the delete done after the restart", func() bool { _, _, _, _, done := m.deleteMutation(); return done })
	if _, _, deletedBy := m.google.counts(); len(deletedBy) != 1 || deletedBy[0] != "mail-access" {
		t.Fatalf("Gmail deleted with %v", deletedBy)
	}
}
