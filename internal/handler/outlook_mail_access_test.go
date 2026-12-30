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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"golang.org/x/oauth2"
)

const (
	graph        = "https://graph.microsoft.com/"
	pushedClient = "pushed-client"
)

var authorizeFormPattern = regexp.MustCompile(`(?s)<form[^>]*action="/api/accounts/oauth2/authorize"[^>]*>.*?</form>`)

// microsoftRequest is one request Microsoft's endpoints received.
type microsoftRequest struct {
	path, client, grantType, scope string
}

// pushedOutlookFixture is alice's Outlook account beside the pushed
// outlook.com app, which has a client of its own.
type pushedOutlookFixture struct {
	*userOAuthFixture
	id string

	mu       sync.Mutex
	requests []microsoftRequest
	// person is whom the next device sign-in names.
	person string
	asked  string
	// added is what a new account's device sign-in asks for.
	added string
}

func newOutlookConsentFixture(t *testing.T) *pushedOutlookFixture {
	t.Helper()
	p := &pushedOutlookFixture{person: "person"}
	p.userOAuthFixture = newUserOAuthFixtureWithConfig(t, p.serveMicrosoft, func(cfg *mailauth.Config) {
		cfg.MicrosoftDeviceCode = true
		cfg.MicrosoftClient.Endpoint.DeviceAuthURL = strings.TrimSuffix(cfg.MicrosoftClient.Endpoint.TokenURL, "/token") + "/devicecode"
	})
	if err := p.h.userCredentials.PutProviderApp(t.Context(), mailauth.ProviderApp{Provider: mailauth.ProviderAppOutlookCom, ClientID: pushedClient, Tenant: "consumers"}); err != nil {
		t.Fatal(err)
	}
	return p
}

// newPushedOutlookFixture is the account as the host's import creates it:
// under the subject the pushed app knows the person by, with no grant yet.
func newPushedOutlookFixture(t *testing.T) *pushedOutlookFixture {
	t.Helper()
	p := newOutlookConsentFixture(t)
	account, err := p.h.userAccounts.CreateAccount(t.Context(), "alice", providers.OutlookAccountRequest("shared@mail.test", "Device Person", p.subjectFor(pushedClient)))
	if err != nil {
		t.Fatal(err)
	}
	p.id = account.ID
	return p
}

// newOwnOutlookFixture is the account connected through Gofer's own device
// sign-in.
func newOwnOutlookFixture(t *testing.T) *pushedOutlookFixture {
	t.Helper()
	p := newOutlookConsentFixture(t)
	if result := p.devicePoll(t, "alice", p.start(t, "alice", "outlook", "add")); result["status"] != "done" || strings.Contains(result["redirect"], "error") {
		t.Fatalf("add: %v", result)
	}
	p.id = p.accounts(t, "alice")[0].ID
	p.mu.Lock()
	p.added, p.requests = p.asked, nil
	p.mu.Unlock()
	return p
}

// subjectFor is the person's subject as client knows them: Microsoft gives
// each app its own.
func (p *pushedOutlookFixture) subjectFor(client string) string {
	return p.person + "@" + client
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
	claims, _ := json.Marshal(map[string]any{"sub": p.subjectFor(r.FormValue("client_id")), "tid": "2ed118eb-711b-44ed-b74e-783b72ab1bfc", "email": "shared@mail.test", "name": "Device Person", "aud": r.FormValue("client_id"), "exp": time.Now().Add(time.Hour).Unix()})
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
	if err := p.h.userCredentials.UpsertForUserFromApp(t.Context(), mailauth.ProviderAppOutlookCom, "alice", p.id, "microsoft", p.subjectFor(pushedClient), "imported-access", "imported-refresh", "Bearer", &expires, scopes); err != nil {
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

// reconnect starts the account's reconnect, from the mail access button when
// mailAccess, and returns its state with the device code request it made.
func (p *pushedOutlookFixture) reconnect(t *testing.T, mailAccess bool) (string, microsoftRequest) {
	t.Helper()
	form := url.Values{"provider": {"outlook"}, "email_address": {"shared@mail.test"}, "flow_action": {"reconnect"}, "account_id": {p.id}}
	if mailAccess {
		form.Set("mail_access", "1")
	}
	return p.startDevice(t, form)
}

func (p *pushedOutlookFixture) startDevice(t *testing.T, form url.Values) (string, microsoftRequest) {
	t.Helper()
	before := len(p.seen())
	state := startedState(t, p.postAuthorize(t, "alice", form))
	requests := p.seen()[before:]
	if len(requests) != 1 || !strings.HasSuffix(requests[0].path, "/devicecode") {
		t.Fatalf("sign-in asked Microsoft %+v", requests)
	}
	return state, requests[0]
}

func TestOutlookReconnectUsesTheGrantsPushedApp(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, graph+"Mail.ReadWrite "+graph+"Mail.Send")

	state, start := p.reconnect(t, true)
	if start.path != "/consumers/oauth2/v2.0/devicecode" || start.client != pushedClient {
		t.Fatalf("device code asked at %s by %q, want the consumers tenant and the pushed client", start.path, start.client)
	}
	if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" {
		t.Fatalf("poll: %v", result)
	}
	if redeem := p.seen()[1]; redeem.path != "/consumers/oauth2/v2.0/token" || redeem.client != pushedClient {
		t.Fatalf("device code redeemed with %+v", redeem)
	}
	if g := p.grant(t); g.app != mailauth.ProviderAppOutlookCom || g.client != pushedClient || !strings.Contains(g.scopes, graph+"SMTP.Send") {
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
	if refresh := p.seen()[2]; refresh.grantType != "refresh_token" || refresh.path != "/consumers/oauth2/v2.0/token" || refresh.client != pushedClient {
		t.Fatalf("refresh went to %+v", refresh)
	}
}

// grantInEveryForm holds its permissions in the forms a grant may: full and
// bare Graph names in any case, IMAP under Outlook's name after an IMAP
// refresh, and sign-in scopes.
const grantInEveryForm = "openid profile " + graph + "Mail.ReadWrite mail.send Calendars.ReadWrite " + graph + "contacts.readwrite User.Read https://outlook.office.com/IMAP.AccessAsUser.All offline_access"

// grantInEveryFormUnderGraph is grantInEveryForm's permissions under Graph's
// names.
var grantInEveryFormUnderGraph = []string{"openid", "email", "profile", "offline_access",
	graph + "Mail.ReadWrite", graph + "Mail.Send", graph + "Calendars.ReadWrite", graph + "Contacts.ReadWrite", graph + "User.Read", graph + "IMAP.AccessAsUser.All"}

func TestOutlookReconnectAsksTheConsentScopes(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, grantInEveryForm)

	_, start := p.reconnect(t, true)
	want := strings.Join(slices.Concat(grantInEveryFormUnderGraph, []string{graph + "SMTP.Send", graph + "MailboxSettings.ReadWrite"}), " ")
	if start.scope != want {
		t.Fatalf("consent asks\n%s\nwant\n%s", start.scope, want)
	}
	for _, scope := range strings.Fields(start.scope) {
		if strings.Contains(scope, "://") && !strings.HasPrefix(scope, graph) {
			t.Errorf("consent names another service's scope %q", scope)
		}
	}
}

// A reconnect other than the mail access button's asks the pushed app for
// what the grant allows, and nothing a tenant's admin may have to approve.
func TestOutlookPlainReconnectOfAPushedGrantAsksNoNewPermission(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, grantInEveryForm)

	_, start := p.reconnect(t, false)
	if want := strings.Join(grantInEveryFormUnderGraph, " "); start.scope != want || start.client != pushedClient {
		t.Fatalf("plain reconnect asks %q with %q\nwant %q with the pushed client", start.scope, start.client, want)
	}
}

// Gofer's own sign-in keeps its own client. Its plain reconnect asks what a
// new sign-in asks; the mail access button adds SMTP sending, which a plain
// reconnect then keeps asking for, since the save records only Microsoft's
// answer.
func TestOutlookReconnectOfOwnSignInKeepsGofersClient(t *testing.T) {
	p := newOwnOutlookFixture(t)
	if !p.needsConsent(t) {
		t.Fatal("a grant without SMTP.Send does not need the consent")
	}
	state, start := p.reconnect(t, false)
	if start.path != "/devicecode" || start.client != "client" || start.scope != p.added || strings.Contains(start.scope, "SMTP.Send") {
		t.Fatalf("plain reconnect = %+v, want Gofer's own client asking %q", start, p.added)
	}
	if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" || !p.needsConsent(t) {
		t.Fatalf("plain reconnect: %v, grant %+v", result, p.grant(t))
	}

	state, start = p.reconnect(t, true)
	if start.path != "/devicecode" || start.client != "client" || !strings.Contains(start.scope, graph+"SMTP.Send") {
		t.Fatalf("mail access = %+v, want Gofer's own client asking for SMTP.Send", start)
	}
	if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" {
		t.Fatalf("poll: %v", result)
	}
	if g := p.grant(t); g.app != "" || g.client != "client" || p.needsConsent(t) {
		t.Fatalf("grant after the consent = %+v", g)
	}

	state, start = p.reconnect(t, false)
	if !strings.Contains(start.scope, graph+"SMTP.Send") {
		t.Fatalf("plain reconnect of a grant allowing SMTP asks %q", start.scope)
	}
	if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" || p.needsConsent(t) {
		t.Fatalf("plain reconnect dropped SMTP: %v, grant %+v", result, p.grant(t))
	}
}

// mail_access widens a reconnect of the account it names, and nothing else.
func TestOutlookMailAccessOnANewSignInAsksNothingMore(t *testing.T) {
	p := newOwnOutlookFixture(t)
	_, start := p.startDevice(t, url.Values{"provider": {"outlook"}, "email_address": {"shared@mail.test"}, "flow_action": {"add"}, "mail_access": {"1"}})
	if start.scope != p.added {
		t.Fatalf("new sign-in with mail_access asks %q, want %q", start.scope, p.added)
	}
}

func TestOutlookReconnectWithAnotherAccountIsRefused(t *testing.T) {
	p := newPushedOutlookFixture(t)
	scopes := graph + "Mail.ReadWrite " + graph + "Mail.Send"
	p.importGrant(t, scopes)
	state, _ := p.reconnect(t, false)
	p.mu.Lock()
	p.person = "other-person"
	p.mu.Unlock()

	if result := p.devicePoll(t, "alice", state); !strings.Contains(result["redirect"], "oauth_identity_mismatch") {
		t.Fatalf("poll with another account: %v", result)
	}
	if g := p.grant(t); g != (savedGrant{mailauth.ProviderAppOutlookCom, pushedClient, scopes}) {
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
	first, _ := p.reconnect(t, true)
	second, _ := p.reconnect(t, true)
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
	if g := p.grant(t); g.app != mailauth.ProviderAppOutlookCom || g.client != pushedClient || p.needsConsent(t) {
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
	var button string
	for _, form := range authorizeFormPattern.FindAllString(before, -1) {
		if strings.Contains(form, "data-mail-access=") {
			button = form
		} else if strings.Contains(form, "mail_access") {
			t.Errorf("another sign-in form asks for mail access: %s", form)
		}
	}
	if !strings.Contains(button, `name="provider" value="outlook"`) || !strings.Contains(button, `name="flow_action" value="reconnect"`) || !strings.Contains(button, `name="mail_access" value="1"`) || strings.Contains(button, "_blank") || strings.Contains(button, "oauth_tab") {
		t.Fatalf("mail access button = %s", button)
	}
	p.importGrant(t, graph+"Mail.ReadWrite "+graph+"SMTP.Send")
	if after := card(); strings.Contains(after, "data-mail-access") {
		t.Fatal("card with SMTP.Send still asks for it")
	}
}

// settingsAccounts is the accounts tab of alice's settings.
func settingsAccounts(t *testing.T, f *userOAuthFixture) string {
	t.Helper()
	rec := httptest.NewRecorder()
	f.h.auth.Middleware(http.HandlerFunc(f.h.handleUserAccountSettings)).ServeHTTP(rec, f.request("alice", "GET", "/settings/accounts", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("settings: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// The settings page shows the note, and the card a service toggle swaps in
// keeps it.
func TestOutlookMailAccessNoteOnTheSettingsPage(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, graph+"Mail.ReadWrite")
	if page := settingsAccounts(t, p.userOAuthFixture); !strings.Contains(page, "data-mail-access-needed") {
		t.Fatalf("settings page has no mail access note:\n%s", page)
	}
	path := "/api/accounts/" + p.id + "/services"
	form := url.Values{"service": {"contacts"}, "enabled": {"false"}, auth.CSRFFormFieldName: {csrfProofForSession(t, p.h.auth, p.sessions["alice"].Token, path)}}
	req := p.request("alice", "POST", path, form.Encode())
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("id", p.id)
	rec := httptest.NewRecorder()
	p.h.auth.Middleware(http.HandlerFunc(p.h.handleUserEmailService)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data-mail-access-needed") {
		t.Fatalf("swapped card: %d\n%s", rec.Code, rec.Body.String())
	}
}

// A grant that cannot be read shows no note, whose button would fail on the
// same read.
func TestOutlookMailAccessNoteNeedsAReadableGrant(t *testing.T) {
	p := newPushedOutlookFixture(t)
	p.importGrant(t, graph+"Mail.ReadWrite")
	if _, err := p.h.userCredentials.MicrosoftNeedsSMTPConsentForUser(t.Context(), "bob", p.id); err == nil {
		t.Fatal("bob read alice's grant")
	}
	accounts := p.accounts(t, "alice")
	p.h.markOutlookMailAccess(t.Context(), "bob", accounts)
	if accounts[0].NeedsMailAccess {
		t.Fatal("a grant that cannot be read is noted")
	}
}

// Without device sign-in the button cannot ask for SMTP sending, so no
// Outlook account is noted.
func TestOutlookMailAccessNoteOnlyWithDeviceSignIn(t *testing.T) {
	f := newUserOAuthFixture(t, nil)
	assertOAuthSuccess(t, f.callback("alice", "outlook", f.start(t, "alice", "outlook", "add"), "alice-grant"))
	if page := settingsAccounts(t, f); strings.Contains(page, "data-mail-access") {
		t.Fatalf("redirect sign-in shows the mail access note:\n%s", page)
	}
}

// Shared mail is allowed and taken back by a reconnect of its own, through the
// client that issued the grant, and no other reconnect asks for more or less.
func TestOutlookSharedReconnectPreservesSeparateConsent(t *testing.T) {
	for name, fixture := range map[string]func(*testing.T) *pushedOutlookFixture{
		"Gofer's own sign-in": newOwnOutlookFixture,
		"a pushed app's": func(t *testing.T) *pushedOutlookFixture {
			p := newPushedOutlookFixture(t)
			p.importGrant(t, graph+"Mail.ReadWrite "+graph+"Mail.Send")
			return p
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := fixture(t)
			if strings.Contains(p.added, ".Shared") {
				t.Fatal("shared scopes on account creation")
			}
			issuer := p.grant(t)
			sharedMail := func(shared string) (string, microsoftRequest) {
				t.Helper()
				return p.startDevice(t, url.Values{"provider": {"outlook"}, "flow_action": {"reconnect"}, "account_id": {p.id}, "email_address": {"shared@mail.test"}, "shared_mail": {shared}})
			}
			finish := func(state string) {
				t.Helper()
				if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" {
					t.Fatalf("reconnect: %v", result)
				}
				if g := p.grant(t); g.app != issuer.app || g.client != issuer.client {
					t.Fatalf("the grant moved to another client: %+v", g)
				}
			}
			check := func(what string, asked microsoftRequest, shared, smtp bool) {
				t.Helper()
				scopes := strings.Fields(asked.scope)
				if asked.client != issuer.client || slices.Contains(scopes, graph+"Mail.ReadWrite.Shared") != shared || slices.Contains(scopes, graph+"Mail.Send.Shared") != shared ||
					slices.Contains(scopes, graph+"SMTP.Send") != smtp || !slices.Contains(scopes, graph+"Mail.ReadWrite") {
					t.Fatalf("%s asked %+v", what, asked)
				}
				if strings.Contains(asked.scope, "gofer:") {
					t.Fatalf("%s sent Gofer's own mark to Microsoft: %q", what, asked.scope)
				}
			}
			state, asked := sharedMail("true")
			check("shared opt-in", asked, true, false)
			finish(state)
			state, asked = p.reconnect(t, false)
			check("plain reconnect with shared mail", asked, true, false)
			finish(state)
			state, asked = p.reconnect(t, true)
			check("mail access with shared mail", asked, true, true)
			finish(state)
			if p.needsConsent(t) {
				t.Fatal("lost SMTP grant")
			}
			const box = "sales@example.com"
			if err := p.h.userStorage.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				return db.AddOutlookMailbox(t.Context(), p.id, p.subjectFor(issuer.client), box)
			}); err != nil {
				t.Fatal(err)
			}
			state, asked = sharedMail("false")
			check("personal reconnect", asked, false, true)
			finish(state)
			_, asked = p.reconnect(t, false)
			check("reconnect after opting out", asked, false, true)
			if err := p.h.userStorage.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				if _, err := db.OutlookSenderMailbox(t.Context(), p.id, box); err != storage.ErrOutlookConsent {
					t.Errorf("opt-out did not stop the sender immediately: %v", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
