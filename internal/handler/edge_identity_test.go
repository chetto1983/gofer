package handler

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
)

// Behind Aura's edge, the cockpit's proxy asks Aura who the person is and
// hands Gofer a signed assertion with every request.

const (
	edgeHeader   = "X-Aura-Identity"
	edgeAudience = "http://aura-gofer:8090/MailClient/edge"
)

type edgeFixture struct {
	*managedMCPFixture
	app http.Handler
}

// newEdgeFixture serves a managed Gofer behind the edge, in front of a
// handler that names the signed-in user, so each test sees whose request
// reached the routes.
func newEdgeFixture(t *testing.T) *edgeFixture {
	t.Helper()
	return newEdgeFixtureServing(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, auth.GetCurrentUser(r.Context()).ID)
	}))
}

// newEdgeFixtureServing is newEdgeFixture in front of routes.
func newEdgeFixtureServing(t *testing.T, routes http.Handler) *edgeFixture {
	t.Helper()
	f := newManagedMCPFixture(t)
	network := edgeNetwork(t)
	f.h.SetNetworkConfig(network)
	app := network.ServeUnderBasePath(f.h.EdgeIdentity(network.Middleware(f.h.auth.Middleware(routes))))
	return &edgeFixture{managedMCPFixture: f, app: app}
}

// edgeNetwork is the HTTP configuration of a Gofer at https://localhost/MailClient
// behind the edge, dialed by Aura as aura-gofer:8090.
func edgeNetwork(t *testing.T) *httpguard.Config {
	t.Helper()
	t.Setenv("GOFER_ADDR", "0.0.0.0:8090")
	t.Setenv("GOFER_BASE_URL", "https://localhost/MailClient")
	t.Setenv("GOFER_TRUSTED_HOSTS", "aura-gofer:8090")
	t.Setenv("GOFER_ALLOWED_CIDRS", "")
	t.Setenv("GOFER_TRUSTED_PROXY_CIDRS", "")
	t.Setenv("GOFER_EDGE_IDENTITY_HEADER", edgeHeader)
	t.Setenv("GOFER_EDGE_IDENTITY_AUDIENCE", edgeAudience)
	network, err := httpguard.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return network
}

// get sends a GET for path on host, with each assertion as one header
// value and cookie as gofer_session when set.
func (f *edgeFixture) get(t *testing.T, host, path, cookie string, assertions ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
	for _, assertion := range assertions {
		request.Header.Add(edgeHeader, assertion)
	}
	if cookie != "" {
		request.AddCookie(&http.Cookie{Name: "gofer_session", Value: cookie})
	}
	response := httptest.NewRecorder()
	f.app.ServeHTTP(response, request)
	return response
}

func (f *edgeFixture) assertion(t *testing.T, subject string) string {
	t.Helper()
	return f.issuer.Token(t, subject, edgeAudience)
}

func sessionCookie(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "gofer_session" && cookie.Value != "" {
			return cookie.Value
		}
	}
	return ""
}

func TestEdgeAssertionBindsSession(t *testing.T) {
	f := newEdgeFixture(t)
	response := f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex))
	if response.Code != http.StatusOK || response.Body.String() != managedMCPAlex {
		t.Fatalf("first request = %d %q", response.Code, response.Body.String())
	}
	cookie := sessionCookie(t, response)
	if cookie == "" {
		t.Fatal("no gofer_session set")
	}
	user, err := f.h.auth.EnsureExternalUser(t.Context(), managedMCPIssuer, managedMCPAlex)
	if err != nil || user.IsAdmin {
		t.Fatalf("Alex = %+v, %v", user, err)
	}
	session, err := f.h.auth.PeekSessionByToken(t.Context(), cookie)
	if err != nil || session == nil || session.UserID != managedMCPAlex || session.StepUpAt == nil {
		t.Fatalf("session = %+v, %v", session, err)
	}
	// The same browser keeps its session: no new one on the next request.
	again := f.get(t, "10.0.0.5", "/MailClient/", cookie, f.assertion(t, managedMCPAlex))
	if again.Code != http.StatusOK || sessionCookie(t, again) != "" {
		t.Fatalf("second request = %d, cookie %q, headers %v", again.Code, sessionCookie(t, again), again.Header())
	}
	if sessions := f.sessionCount(t); sessions != 1 {
		t.Fatalf("%d sessions, want 1", sessions)
	}
}

func (f *edgeFixture) sessionCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestEdgeAssertionRebindsSessionToNewSubject(t *testing.T) {
	f := newEdgeFixture(t)
	alex := sessionCookie(t, f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)))
	response := f.get(t, "10.0.0.5", "/MailClient/", alex, f.assertion(t, managedMCPSam))
	if response.Code != http.StatusOK || response.Body.String() != managedMCPSam {
		t.Fatalf("Alex's cookie with Sam's assertion = %d %q", response.Code, response.Body.String())
	}
	if sam := sessionCookie(t, response); sam == "" || sam == alex {
		t.Fatalf("Sam's cookie = %q", sam)
	}
	// Alex left this browser: the session the cookie named is signed out, not left alive.
	if session, err := f.h.auth.PeekSessionByToken(t.Context(), alex); err != nil || session != nil {
		t.Fatalf("Alex's session after the rebind = %+v, %v", session, err)
	}
}

func TestEdgeModeRefusesSessionWithoutAssertion(t *testing.T) {
	f := newEdgeFixture(t)
	cookie := sessionCookie(t, f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)))
	for _, host := range []string{"10.0.0.5", "tunnel.example", "aura-gofer:8090"} {
		if response := f.get(t, host, "/MailClient/", cookie); response.Code != http.StatusUnauthorized || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s: a session with no assertion = %d %q", host, response.Code, response.Body.String())
		}
	}
	// The admin API takes a bearer, but behind the edge only the loopback
	// door reaches it without an assertion.
	request := httptest.NewRequest(http.MethodGet, "http://10.0.0.5/MailClient/api/admin/v1/users", nil)
	request.Header.Set("Authorization", "Bearer gofer_admin_token")
	response := httptest.NewRecorder()
	f.app.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("admin API through the edge with no assertion = %d", response.Code)
	}
}

func TestEdgeAssertionRefusesForeignTokens(t *testing.T) {
	f := newEdgeFixture(t)
	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mutated := func(change func(jwt.MapClaims)) jwt.MapClaims {
		claims := f.issuer.Claims(managedMCPAlex, edgeAudience)
		change(claims)
		return claims
	}
	signWith := func(method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
		token := jwt.NewWithClaims(method, claims)
		token.Header["kid"] = f.issuer.KID
		raw, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	valid := f.issuer.Claims(managedMCPAlex, edgeAudience)
	now := time.Now()
	for name, assertions := range map[string][]string{
		"bad signature":    {signWith(jwt.SigningMethodEdDSA, otherKey, valid)},
		"MCP audience":     {f.issuer.Token(t, managedMCPAlex, "http://aura-gofer:8090/mcp")},
		"expired":          {f.issuer.Sign(t, mutated(func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Minute).Unix() }))},
		"expiring now":     {f.issuer.Sign(t, mutated(func(c jwt.MapClaims) { c["exp"] = now.Unix() }))},
		"not yet valid":    {f.issuer.Sign(t, mutated(func(c jwt.MapClaims) { c["nbf"] = now.Add(10 * time.Minute).Unix() }))},
		"non-UUID subject": {f.issuer.Sign(t, mutated(func(c jwt.MapClaims) { c["sub"] = "alex" }))},
		"other issuer":     {f.issuer.Sign(t, mutated(func(c jwt.MapClaims) { c["iss"] = "https://other.example" }))},
		"alg none":         {signWith(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, valid)},
		"HS256 with the public key": {signWith(jwt.SigningMethodHS256,
			[]byte(f.issuer.Key.Public().(ed25519.PublicKey)), valid)},
		"audience array": {f.issuer.Sign(t, mutated(func(c jwt.MapClaims) {
			c["aud"] = []string{edgeAudience, "http://aura-gofer:8090/mcp"}
		}))},
		"audience with a slash": {f.issuer.Token(t, managedMCPAlex, edgeAudience+"/")},
		"empty header":          {""},
		"malformed header":      {"Bearer " + f.issuer.Sign(t, valid)},
		"duplicate header":      {f.issuer.Sign(t, valid), f.issuer.Sign(t, valid)},
	} {
		response := f.get(t, "10.0.0.5", "/MailClient/", "", assertions...)
		if response.Code != http.StatusUnauthorized || sessionCookie(t, response) != "" {
			t.Errorf("%s: %d, cookie %q; want 401 and none", name, response.Code, sessionCookie(t, response))
		}
	}
	if users, identities := f.userCount(t); users != 0 || identities != 0 {
		t.Fatalf("%d users and %d identities created", users, identities)
	}
	// The claims all the refusals start from pass, so each refusal is its change.
	if response := f.get(t, "10.0.0.5", "/MailClient/", "", f.issuer.Sign(t, valid)); response.Code != http.StatusOK {
		t.Fatalf("valid assertion = %d", response.Code)
	}
}

// An unreachable key set refuses, never lets the request through.
func TestEdgeAssertionRefusedWhenKeysAreUnreachable(t *testing.T) {
	f := newEdgeFixture(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	f.h.ownedMailbox.mcpExternal = newMCPExternalVerifier(t.Context(), &MCPExternalIssuer{
		Issuer: managedMCPIssuer, JWKSURL: closed.URL + "/oauth/jwks", Audiences: managedMCPAudiences,
	})
	if response := f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)); response.Code != http.StatusUnauthorized {
		t.Fatalf("assertion with no reachable keys = %d", response.Code)
	}
}

// A user Gofer cannot sign in is refused without a session, and a failing
// database is a server error with no session either.
func TestEdgeAssertionFailsClosed(t *testing.T) {
	f := newEdgeFixture(t)
	if response := f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)); response.Code != http.StatusOK {
		t.Fatalf("Alex = %d", response.Code)
	}
	if _, err := f.system.Write().Exec(`UPDATE users SET status = 'disabled' WHERE id = ?`, managedMCPAlex); err != nil {
		t.Fatal(err)
	}
	if response := f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)); response.Code != http.StatusUnauthorized || sessionCookie(t, response) != "" {
		t.Fatalf("disabled Alex = %d", response.Code)
	}
	before := f.sessionCount(t)
	if err := f.system.Close(); err != nil {
		t.Fatal(err)
	}
	response := f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPSam))
	if response.Code/100 != 5 || sessionCookie(t, response) != "" {
		t.Fatalf("closed database = %d, cookie %q", response.Code, sessionCookie(t, response))
	}
	if before != 1 {
		t.Fatalf("%d sessions before the failure", before)
	}
}

// The edge does not say how it signed the person in, so its sessions are
// single-factor: a person Gofer requires a second factor of gets no new
// one, while a browser already signed in keeps its session.
func TestEdgeSessionRefusedWhenGoferRequiresASecondFactor(t *testing.T) {
	f := newEdgeFixture(t)
	cookie := sessionCookie(t, f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)))
	if _, err := f.system.Write().Exec(`UPDATE users SET mfa_required = 1 WHERE id = ?`, managedMCPAlex); err != nil {
		t.Fatal(err)
	}
	if response := f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)); response.Code != http.StatusForbidden || sessionCookie(t, response) != "" {
		t.Fatalf("new browser = %d, cookie %q", response.Code, sessionCookie(t, response))
	}
	if response := f.get(t, "10.0.0.5", "/MailClient/", cookie, f.assertion(t, managedMCPAlex)); response.Code != http.StatusOK {
		t.Fatalf("signed-in browser = %d", response.Code)
	}
}

// The step-up is written when half its window has gone, not per request.
func TestEdgeStepUpIsRefreshedOnlyWhenAging(t *testing.T) {
	f := newEdgeFixture(t)
	cookie := sessionCookie(t, f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)))
	stepUp := func() time.Time {
		t.Helper()
		var at time.Time
		if err := f.system.Read().QueryRow(`SELECT step_up_at FROM sessions`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	for name, age := range map[string]time.Duration{"recent": time.Minute, "aging": 6 * time.Minute} {
		old := time.Now().UTC().Add(-age).Truncate(time.Second)
		if _, err := f.system.Write().Exec(`UPDATE sessions SET step_up_at = ?`, old); err != nil {
			t.Fatal(err)
		}
		if response := f.get(t, "10.0.0.5", "/MailClient/", cookie, f.assertion(t, managedMCPAlex)); response.Code != http.StatusOK {
			t.Fatalf("%s: %d", name, response.Code)
		}
		if refreshed := stepUp().After(old); refreshed != (name == "aging") {
			t.Errorf("%s step-up: refreshed %v", name, refreshed)
		}
	}
}

// One browser, two identities: whatever order the assertions arrive in, no
// request is served as anyone but the identity its own assertion names. A
// request still holding a session that a racing switch of person has just
// revoked is refused rather than served; the next one signs in again.
func TestEdgeAssertionsRacingOnOneCookieJar(t *testing.T) {
	f := newEdgeFixture(t)
	alex, sam := f.assertion(t, managedMCPAlex), f.assertion(t, managedMCPSam)
	var jar struct {
		sync.Mutex
		cookie string
	}
	// The jar starts with Alex's session, so both the kept and the rebound
	// session are exercised.
	jar.cookie = sessionCookie(t, f.get(t, "10.0.0.5", "/MailClient/", "", alex))
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			subject, assertion := managedMCPAlex, alex
			if i%2 == 1 {
				subject, assertion = managedMCPSam, sam
			}
			jar.Lock()
			cookie := jar.cookie
			jar.Unlock()
			request := httptest.NewRequest(http.MethodGet, "http://10.0.0.5/MailClient/", nil)
			request.Header.Set(edgeHeader, assertion)
			if cookie != "" {
				request.AddCookie(&http.Cookie{Name: "gofer_session", Value: cookie})
			}
			response := httptest.NewRecorder()
			f.app.ServeHTTP(response, request)
			served := response.Code == http.StatusOK
			if served && response.Body.String() != subject || !served && response.Code != http.StatusSeeOther {
				t.Errorf("request %d as %s served %d %q", i, subject, response.Code, response.Body.String())
			}
			for _, set := range response.Result().Cookies() {
				if set.Name == "gofer_session" {
					jar.Lock()
					jar.cookie = set.Value
					jar.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	for subject, assertion := range map[string]string{managedMCPAlex: alex, managedMCPSam: sam} {
		if response := f.get(t, "10.0.0.5", "/MailClient/", jar.cookie, assertion); response.Code != http.StatusOK || response.Body.String() != subject {
			t.Errorf("after the race, %s = %d %q", subject, response.Code, response.Body.String())
		}
	}
}

// The assertion reaches no handler: Gofer's routes never see the header.
func TestEdgeAssertionHeaderIsNotPassedOn(t *testing.T) {
	f := newEdgeFixture(t)
	var seen []string
	f.app = f.h.network.ServeUnderBasePath(f.h.EdgeIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Values(edgeHeader)
		w.WriteHeader(http.StatusNoContent)
	})))
	if response := f.get(t, "10.0.0.5", "/MailClient/", "", f.assertion(t, managedMCPAlex)); response.Code != http.StatusNoContent || len(seen) != 0 {
		t.Fatalf("handler saw %q (%d)", seen, response.Code)
	}
}

func TestEdgeAssertionKeepsOtherCookies(t *testing.T) {
	f := newEdgeFixture(t)
	var cookies []*http.Cookie
	f.app = f.h.network.ServeUnderBasePath(f.h.EdgeIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookies = r.Cookies()
		w.WriteHeader(http.StatusNoContent)
	})))
	request := httptest.NewRequest(http.MethodGet, "http://10.0.0.5/MailClient/", nil)
	request.Header.Set(edgeHeader, f.assertion(t, managedMCPAlex))
	request.Header.Set("Cookie", "gofer_theme=dark; gofer_session=stale-one; gofer_session=stale-two; gofer_lang=it")
	response := httptest.NewRecorder()
	f.app.ServeHTTP(response, request)
	fresh := sessionCookie(t, response)
	got := map[string][]string{}
	for _, cookie := range cookies {
		got[cookie.Name] = append(got[cookie.Name], cookie.Value)
	}
	if fresh == "" || fmt.Sprint(got["gofer_session"]) != "["+fresh+"]" || fmt.Sprint(got["gofer_theme"]) != "[dark]" || fmt.Sprint(got["gofer_lang"]) != "[it]" {
		t.Fatalf("cookies passed on = %v, fresh session %q", got, fresh)
	}
}

func TestEdgeTokenIsNotAnMCPToken(t *testing.T) {
	f := newEdgeFixture(t)
	if status := f.postMCP(t, f.assertion(t, managedMCPAlex)); status != http.StatusUnauthorized {
		t.Fatalf("edge assertion as an MCP bearer = %d", status)
	}
	if !strings.HasPrefix(edgeAudience, "http://aura-gofer:8090/") {
		t.Fatal("fixture audience moved")
	}
}
