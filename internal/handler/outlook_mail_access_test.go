package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"golang.org/x/oauth2"
)

const graph = "https://graph.microsoft.com/"

var authorizeFormPattern = regexp.MustCompile(`(?s)<form[^>]*action="/api/accounts/oauth2/authorize"[^>]*>.*?</form>`)

// microsoftRequest is one request Microsoft's endpoints received.
type microsoftRequest struct {
	path, client, grantType, scope string
}

// pushedOutlookFixture is alice's Outlook account, connected through Gofer's
// own client, beside the pushed outlook.com app on another client.
type pushedOutlookFixture struct {
	*userOAuthFixture
	id string

	mu       sync.Mutex
	requests []microsoftRequest
	// subject is whose account the next device sign-in names.
	subject string
	asked   string
}

func newPushedOutlookFixture(t *testing.T) *pushedOutlookFixture {
	t.Helper()
	p := &pushedOutlookFixture{subject: "same-subject"}
	p.userOAuthFixture = newUserOAuthFixtureWithConfig(t, p.serveMicrosoft, func(cfg *mailauth.Config) {
		cfg.MicrosoftDeviceCode = true
		cfg.MicrosoftClient.Endpoint.DeviceAuthURL = strings.TrimSuffix(cfg.MicrosoftClient.Endpoint.TokenURL, "/token") + "/devicecode"
	})
	if err := p.h.userCredentials.PutProviderApp(t.Context(), mailauth.ProviderApp{Provider: mailauth.ProviderAppOutlookCom, ClientID: "pushed-client", Tenant: "consumers"}); err != nil {
		t.Fatal(err)
	}
	if result := p.devicePoll(t, "alice", p.start(t, "alice", "outlook", "add")); result["status"] != "done" || strings.Contains(result["redirect"], "error") {
		t.Fatalf("add: %v", result)
	}
	p.id = p.accounts(t, "alice")[0].ID
	p.mu.Lock()
	p.requests = nil
	p.mu.Unlock()
	return p
}

// serveMicrosoft answers device sign-ins and refreshes, at Gofer's own
// endpoint or a pushed app's tenant. A device grant allows what was asked,
// for whichever client asked.
func (p *pushedOutlookFixture) serveMicrosoft(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasSuffix(r.URL.Path, "/devicecode") && !(strings.HasSuffix(r.URL.Path, "/token") && r.URL.Path != "/token") && !(r.URL.Path == "/token" && r.FormValue("device_code") != "") {
		return false
	}
	_ = r.ParseForm()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, microsoftRequest{path: r.URL.Path, client: r.FormValue("client_id"), grantType: r.FormValue("grant_type"), scope: r.FormValue("scope")})
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/devicecode") {
		p.asked = r.FormValue("scope")
		_, _ = w.Write([]byte(`{"device_code":"device-secret","user_code":"WXYZ-9876","verification_uri":"https://microsoft.com/devicelogin","expires_in":900,"interval":5}`))
		return true
	}
	if r.FormValue("grant_type") == "refresh_token" {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "refreshed-access", "token_type": "Bearer", "expires_in": 3600, "scope": r.FormValue("scope")})
		return true
	}
	var allowed []string
	for _, scope := range strings.Fields(p.asked) {
		if strings.HasPrefix(scope, graph) {
			allowed = append(allowed, scope)
		}
	}
	claims, _ := json.Marshal(map[string]any{"sub": p.subject, "email": "shared@mail.test", "name": "Device Person", "aud": r.FormValue("client_id"), "exp": time.Now().Add(time.Hour).Unix()})
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "device-access", "refresh_token": "device-refresh", "token_type": "Bearer", "expires_in": 3600, "scope": strings.Join(allowed, " "), "id_token": "header." + base64.RawURLEncoding.EncodeToString(claims) + ".signature"})
	return true
}

func (p *pushedOutlookFixture) seen() []microsoftRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]microsoftRequest(nil), p.requests...)
}

// importGrant makes the account's grant one the pushed app issued, allowing
// scopes, as the host's import saves it.
func (p *pushedOutlookFixture) importGrant(t *testing.T, scopes string) {
	t.Helper()
	expires := time.Now().Add(time.Hour)
	if err := p.h.userCredentials.UpsertForUserFromApp(t.Context(), mailauth.ProviderAppOutlookCom, "alice", p.id, "microsoft", "same-subject", "imported-access", "imported-refresh", "Bearer", &expires, scopes); err != nil {
		t.Fatal(err)
	}
}

type savedGrant struct{ app, client, scopes string }

func (p *pushedOutlookFixture) grant(t *testing.T) savedGrant {
	t.Helper()
	var g savedGrant
	if err := p.h.db.Read().QueryRow(`SELECT provider_app,client_id,granted_scopes FROM gofer_mailbox_credentials WHERE account_id=?`, p.id).Scan(&g.app, &g.client, &g.scopes); err != nil {
		t.Fatal(err)
	}
	return g
}

func (p *pushedOutlookFixture) needsConsent(t *testing.T) bool {
	t.Helper()
	needs, err := p.h.userCredentials.MicrosoftNeedsSMTPConsentForUser(t.Context(), "alice", p.id)
	if err != nil {
		t.Fatal(err)
	}
	return needs
}

// reconnect starts the account's reconnect and returns its state with the
// device code request it made.
func (p *pushedOutlookFixture) reconnect(t *testing.T) (string, microsoftRequest) {
	t.Helper()
	before := len(p.seen())
	state := p.startReconnect(t, "alice", "outlook", p.id)
	requests := p.seen()[before:]
	if len(requests) != 1 || !strings.HasSuffix(requests[0].path, "/devicecode") {
		t.Fatalf("reconnect asked Microsoft %+v", requests)
	}
	return state, requests[0]
}

func TestOutlookReconnectUsesTheGrantsPushedApp(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, graph+"Mail.ReadWrite "+graph+"Mail.Send")

	state, start := p.reconnect(t)
	if start.path != "/consumers/oauth2/v2.0/devicecode" || start.client != "pushed-client" {
		t.Fatalf("device code asked at %s by %q, want the consumers tenant and the pushed client", start.path, start.client)
	}
	if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" {
		t.Fatalf("poll: %v", result)
	}
	if redeem := p.seen()[1]; redeem.path != "/consumers/oauth2/v2.0/token" || redeem.client != "pushed-client" {
		t.Fatalf("device code redeemed with %+v", redeem)
	}
	if g := p.grant(t); g.app != mailauth.ProviderAppOutlookCom || g.client != "pushed-client" || !strings.Contains(g.scopes, graph+"SMTP.Send") {
		t.Fatalf("grant after the consent = %+v", g)
	}
	if p.needsConsent(t) {
		t.Fatal("the grant still needs the consent")
	}
	if accounts := p.accounts(t, "alice"); len(accounts) != 1 || accounts[0].ID != p.id {
		t.Fatalf("reconnect replaced the account: %+v", accounts)
	}
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, p.client)
	if _, err := p.h.userCredentials.RefreshOAuthTokenForUser(ctx, "alice", p.id); err != nil {
		t.Fatalf("refresh after the consent: %v", err)
	}
	if refresh := p.seen()[2]; refresh.grantType != "refresh_token" || refresh.path != "/consumers/oauth2/v2.0/token" || refresh.client != "pushed-client" {
		t.Fatalf("refresh went to %+v", refresh)
	}
}

func TestOutlookReconnectAsksTheConsentScopes(t *testing.T) {
	p := newPushedOutlookFixture(t)
	// The forms a grant may hold its permissions in: full and bare Graph
	// names in any case, IMAP under Outlook's name after an IMAP refresh,
	// and sign-in scopes.
	p.importGrant(t, "openid profile "+graph+"Mail.ReadWrite mail.send Calendars.ReadWrite "+graph+"contacts.readwrite User.Read https://outlook.office.com/IMAP.AccessAsUser.All offline_access")

	_, start := p.reconnect(t)
	want := []string{"openid", "email", "profile", "offline_access",
		graph + "Mail.ReadWrite", graph + "Mail.Send", graph + "Calendars.ReadWrite", graph + "Contacts.ReadWrite", graph + "User.Read",
		graph + "SMTP.Send", graph + "IMAP.AccessAsUser.All", graph + "MailboxSettings.ReadWrite"}
	if start.scope != strings.Join(want, " ") {
		t.Fatalf("consent asks\n%s\nwant\n%s", start.scope, strings.Join(want, " "))
	}
	for _, scope := range strings.Fields(start.scope) {
		if strings.Contains(scope, "://") && !strings.HasPrefix(scope, graph) {
			t.Errorf("consent names another service's scope %q", scope)
		}
	}
}

// Gofer's own sign-in keeps its own client; its consent adds the same
// permissions.
func TestOutlookReconnectOfOwnSignInKeepsGofersClient(t *testing.T) {
	p := newPushedOutlookFixture(t)
	if !p.needsConsent(t) {
		t.Fatal("a grant without SMTP.Send does not need the consent")
	}
	state, start := p.reconnect(t)
	if start.path != "/devicecode" || start.client != "client" || !strings.Contains(start.scope, graph+"SMTP.Send") {
		t.Fatalf("device code = %+v, want Gofer's own client asking for SMTP.Send", start)
	}
	if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" {
		t.Fatalf("poll: %v", result)
	}
	if g := p.grant(t); g.app != "" || g.client != "client" || p.needsConsent(t) {
		t.Fatalf("grant after the consent = %+v", g)
	}
}

func TestOutlookReconnectWithAnotherAccountIsRefused(t *testing.T) {
	p := newPushedOutlookFixture(t)
	scopes := graph + "Mail.ReadWrite " + graph + "Mail.Send"
	p.importGrant(t, scopes)
	state, _ := p.reconnect(t)
	p.mu.Lock()
	p.subject = "other-subject"
	p.mu.Unlock()

	if result := p.devicePoll(t, "alice", state); !strings.Contains(result["redirect"], "oauth_identity_mismatch") {
		t.Fatalf("poll with another account: %v", result)
	}
	if g := p.grant(t); g != (savedGrant{mailauth.ProviderAppOutlookCom, "pushed-client", scopes}) {
		t.Fatalf("grant after the refusal = %+v", g)
	}
	token, err := p.h.userCredentials.GetOAuthTokenForUser(t.Context(), "alice", p.id)
	if err != nil || token != "imported-access" {
		t.Fatalf("token after the refusal = %q, %v", token, err)
	}
	if accounts := p.accounts(t, "alice"); len(accounts) != 1 {
		t.Fatalf("accounts after the refusal: %+v", accounts)
	}
}

// Two reconnects of one account both finish, one after the other, and the
// grant stays the pushed app's.
func TestOutlookReconnectsRacing(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, graph+"Mail.ReadWrite")
	first, _ := p.reconnect(t)
	second, _ := p.reconnect(t)
	results := make([]map[string]string, 2)
	var wg sync.WaitGroup
	for i, state := range []string{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			form := url.Values{"state": {state}, auth.CSRFFormFieldName: {csrfProofForSession(t, p.h.auth, p.sessions["alice"].Token, microsoftDeviceSignInPath)}}
			rec := httptest.NewRecorder()
			p.h.auth.Middleware(http.HandlerFunc(p.h.handleUserMicrosoftDeviceSignInPoll)).ServeHTTP(rec, p.request("alice", "POST", microsoftDeviceSignInPath, form.Encode()))
			_ = json.Unmarshal(rec.Body.Bytes(), &results[i])
		}()
	}
	wg.Wait()
	for i, result := range results {
		if result["redirect"] != "/settings/accounts?account_reconnected=1" {
			t.Errorf("reconnect %d: %v", i, result)
		}
	}
	if g := p.grant(t); g.app != mailauth.ProviderAppOutlookCom || g.client != "pushed-client" || p.needsConsent(t) {
		t.Fatalf("grant after both = %+v", g)
	}
	if accounts := p.accounts(t, "alice"); len(accounts) != 1 {
		t.Fatalf("accounts after both: %+v", accounts)
	}
}

// The account card shows the note and a button that runs the reconnect in
// the frame, until the grant allows sending over SMTP.
func TestOutlookMailAccessNoteOnAccountCard(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, graph+"Mail.ReadWrite")
	card := func() string {
		accounts := p.accounts(t, "alice")
		p.h.markOutlookMailAccess(t.Context(), "alice", accounts)
		var out bytes.Buffer
		if err := views.SettingsAccountCard(accounts[0]).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	before := card()
	if !strings.Contains(before, "data-mail-access-needed") || !strings.Contains(before, `data-mail-access="`+p.id+`"`) {
		t.Fatalf("card without SMTP.Send has no note or button:\n%s", before)
	}
	forms := authorizeFormPattern.FindAllString(before, -1)
	var button string
	for _, form := range forms {
		if strings.Contains(form, "data-mail-access=") {
			button = form
		}
	}
	if !strings.Contains(button, `name="provider" value="outlook"`) || !strings.Contains(button, `name="flow_action" value="reconnect"`) || strings.Contains(button, "_blank") || strings.Contains(button, "oauth_tab") {
		t.Fatalf("mail access button = %s", button)
	}
	p.importGrant(t, graph+"Mail.ReadWrite "+graph+"SMTP.Send")
	if after := card(); strings.Contains(after, "data-mail-access") {
		t.Fatal("card with SMTP.Send still asks for it")
	}
}
