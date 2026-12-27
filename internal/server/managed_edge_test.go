package server

import (
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/handler/mcptest"
)

// Behind Aura's edge, the deployment Aura's compose.yaml runs: one base
// URL, every address of the cockpit, and the Compose name for /mcp.

const (
	edgeHeader      = "X-Aura-Identity"
	edgeAudience    = "http://aura-gofer:8090/MailClient/edge"
	edgeMCPAudience = "http://aura-gofer:8090/mcp"
	edgeAlex        = "5c1f0e7a-0000-4000-8000-0000000000a1"
	edgeSam         = "5c1f0e7a-0000-4000-8000-0000000000a2"
)

func edgeEnvironment(t *testing.T) *mcptest.Issuer {
	t.Helper()
	managedTestEnvironment(t)
	issuer := mcptest.NewIssuer(t, "http://127.0.0.1:9080")
	t.Setenv("GOFER_SECRET_KEY", "")
	t.Setenv("GOFER_ADDR", "0.0.0.0:8090")
	t.Setenv("GOFER_BASE_URL", "https://localhost/MailClient")
	t.Setenv("GOFER_TRUSTED_HOSTS", "aura-gofer:8090")
	t.Setenv("GOFER_MCP_ISSUER", issuer.Issuer)
	t.Setenv("GOFER_MCP_JWKS_URL", issuer.JWKSURL)
	t.Setenv("GOFER_MCP_AUDIENCES", "http://127.0.0.1:8097/mcp,"+edgeMCPAudience)
	t.Setenv("GOFER_EDGE_IDENTITY_HEADER", edgeHeader)
	t.Setenv("GOFER_EDGE_IDENTITY_AUDIENCE", edgeAudience)
	return issuer
}

func openEdgeApplication(t *testing.T, path string) *managedApplication {
	t.Helper()
	app, err := newManagedApplication(t.Context(), path, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

type edgeRequest struct {
	method, host, path, assertion, cookie, origin, body string
}

func (e edgeRequest) send(app http.Handler) *httptest.ResponseRecorder {
	method := e.method
	if method == "" {
		method = http.MethodGet
	}
	request := httptest.NewRequest(method, "http://"+e.host+e.path, strings.NewReader(e.body))
	if e.body != "" {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if e.assertion != "" {
		request.Header.Set(edgeHeader, e.assertion)
	}
	if e.cookie != "" {
		request.AddCookie(&http.Cookie{Name: "gofer_session", Value: e.cookie})
	}
	if e.origin != "" {
		request.Header.Set("Origin", e.origin)
	}
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	return response
}

func edgeSessionCookie(response *httptest.ResponseRecorder) *http.Cookie {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "gofer_session" && cookie.Value != "" {
			return cookie
		}
	}
	return nil
}

// TestEdgeModeNeedsManagedAndIssuer: edge mode is the edge's users, made in
// managed mode and checked with the trusted issuer's keys.
func TestEdgeModeNeedsManagedAndIssuer(t *testing.T) {
	issuer := edgeEnvironment(t)
	t.Setenv("GOFER_MCP_ISSUER", "")
	_, err := newManagedApplication(t.Context(), filepath.Join(t.TempDir(), "central.db"), 1)
	if err == nil || !strings.Contains(err.Error(), "GOFER_MCP_ISSUER") {
		t.Fatalf("edge mode without an issuer = %v", err)
	}
	t.Setenv("GOFER_MCP_ISSUER", issuer.Issuer)
	app := openEdgeApplication(t, filepath.Join(t.TempDir(), "central.db"))
	if err := app.httpConfig.ValidateEdge(false, true); err == nil || !strings.Contains(err.Error(), "managed") {
		t.Fatalf("edge mode outside managed mode = %v", err)
	}
}

// Through every middleware: an asserted request is served on whatever
// address the cockpit was reached at, Origin must be that address, and
// everything else keeps its own door.
func TestEdgeModeServesEveryAddressOfTheCockpit(t *testing.T) {
	issuer := edgeEnvironment(t)
	app := openEdgeApplication(t, filepath.Join(t.TempDir(), "central.db"))
	served := withHealth(app, app.ready)
	alex := issuer.Token(t, edgeAlex, edgeAudience)

	for _, host := range []string{"10.0.0.5", "tunnel.example", "localhost"} {
		response := edgeRequest{host: host, path: "/MailClient/", assertion: alex}.send(served)
		cookie := edgeSessionCookie(response)
		if response.Code != http.StatusOK || cookie == nil {
			t.Fatalf("%s: inbox = %d %v", host, response.Code, response.Header())
		}
		if cookie.Path != "/MailClient" || !cookie.Secure || !cookie.HttpOnly {
			t.Fatalf("%s: session cookie %+v", host, cookie)
		}
		// A write from the address itself reaches the session's own check
		// (CSRF); one naming another address stops at the guard.
		post := edgeRequest{method: http.MethodPost, host: host, path: "/MailClient/settings/security/sessions/revoke-others",
			assertion: alex, cookie: cookie.Value, origin: "https://" + host}.send(served)
		if post.Code != http.StatusForbidden || !strings.Contains(post.Body.String(), "CSRF") || blockedByGuard(post) {
			t.Fatalf("%s: write from its own origin = %d %q", host, post.Code, post.Body.String())
		}
		post = edgeRequest{method: http.MethodPost, host: host, path: "/MailClient/settings/security/sessions/revoke-others",
			assertion: alex, cookie: cookie.Value, origin: "https://elsewhere.example"}.send(served)
		if !blockedByGuard(post) {
			t.Fatalf("%s: write from another origin = %d %q", host, post.Code, post.Body.String())
		}
	}
	for host, want := range map[string]int{"10.0.0.5": http.StatusUnauthorized, "aura-gofer:8090": http.StatusUnauthorized} {
		if response := (edgeRequest{host: host, path: "/MailClient/"}).send(served); response.Code != want {
			t.Errorf("%s without an assertion = %d, want %d", host, response.Code, want)
		}
	}
	bearer := issuer.Token(t, edgeAlex, edgeMCPAudience)
	for host, want := range map[string]int{
		"aura-gofer:8090": http.StatusOK, "127.0.0.1:8097": http.StatusOK,
		"evil.example:8090": http.StatusMisdirectedRequest, "10.0.0.5": http.StatusMisdirectedRequest,
	} {
		if response := mcpRequestTo(served, host, bearer, managedMCPInitialize); response.Code != want {
			t.Errorf("/mcp on %s = %d, want %d", host, response.Code, want)
		}
	}
	if response := mcpRequestTo(served, "aura-gofer:8090", alex, managedMCPInitialize); response.Code != http.StatusUnauthorized {
		t.Errorf("an edge assertion as the MCP bearer = %d", response.Code)
	}
	probe := httptest.NewRecorder()
	served.ServeHTTP(probe, httptest.NewRequest(http.MethodGet, "http://aura-gofer:8090/healthz", nil))
	if probe.Code != http.StatusOK {
		t.Errorf("health probe = %d", probe.Code)
	}
}

func TestEdgeModeLoopbackIsAdminDoor(t *testing.T) {
	edgeEnvironment(t)
	served := withHealth(openEdgeApplication(t, filepath.Join(t.TempDir(), "central.db")), nil)
	door := "127.0.0.1:8097"
	response := edgeRequest{host: door, path: "/MailClient/"}.send(served)
	if location := response.Header().Get("Location"); response.Code/100 != 3 || !strings.HasPrefix(location, "/MailClient/setup") && !strings.HasPrefix(location, "/MailClient/login") {
		t.Fatalf("admin door home = %d %q", response.Code, location)
	}
	page := edgeRequest{host: door, path: "/MailClient/setup"}.send(served)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `action="/MailClient/setup`) {
		t.Fatalf("admin door setup page = %d", page.Code)
	}
	// Its origin is the door's own, over plain HTTP: a form posted from it
	// passes the guard, one claiming the base URL's origin does not.
	own := edgeRequest{method: http.MethodPost, host: door, path: "/MailClient/setup", origin: "http://" + door, body: "x=1"}.send(served)
	foreign := edgeRequest{method: http.MethodPost, host: door, path: "/MailClient/setup", origin: "https://localhost", body: "x=1"}.send(served)
	if blockedByGuard(own) || !blockedByGuard(foreign) {
		t.Fatalf("setup post from the door = %d %q, from the base URL's origin = %d", own.Code, own.Body.String(), foreign.Code)
	}
	// The door is the absence of an assertion: a forged one sent to it is still checked.
	forged := edgeRequest{host: door, path: "/MailClient/", assertion: "eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJmb3JnZWQifQ.c2lnbmF0dXJl"}.send(served)
	if forged.Code != http.StatusUnauthorized || forged.Header().Get("Set-Cookie") != "" {
		t.Fatalf("forged assertion at the door = %d, cookie %q", forged.Code, forged.Header().Get("Set-Cookie"))
	}
}

func blockedByGuard(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), "Cross-origin request blocked")
}

// TestEdgeAssertionSatisfiesStepUp: a person the edge signed in has no
// Gofer password to re-enter, and needs none.
func TestEdgeAssertionSatisfiesStepUp(t *testing.T) {
	issuer := edgeEnvironment(t)
	served := withHealth(openEdgeApplication(t, filepath.Join(t.TempDir(), "central.db")), nil)
	page := edgeRequest{host: "10.0.0.5", path: "/MailClient/settings/security", assertion: issuer.Token(t, edgeAlex, edgeAudience)}.send(served)
	if page.Code != http.StatusOK {
		t.Fatalf("security page = %d %v", page.Code, page.Header())
	}
	if body := page.Body.String(); !strings.Contains(body, "data-passkey-registration") {
		t.Fatal("security page asks to verify again before adding a passkey")
	}
}

var leavingPagePattern = regexp.MustCompile(`<meta http-equiv="refresh" content="0;url=([^"]*)">`)

// leavingAddress is where the page a form that leaves Gofer answers with sends
// the browser.
func leavingAddress(t *testing.T, response *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	refresh := leavingPagePattern.FindStringSubmatch(response.Body.String())
	if response.Code != http.StatusOK || refresh == nil {
		t.Fatalf("the form leads nowhere outside: %d %q %s", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	address, err := url.Parse(html.UnescapeString(refresh[1]))
	if err != nil {
		t.Fatal(err)
	}
	return address
}

// TestGoogleStateUsesRequestPublicURL: Gmail's relay sends the browser back
// to the address it started from.
func TestGoogleStateUsesRequestPublicURL(t *testing.T) {
	issuer := edgeEnvironment(t)
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "edge-test.apps.googleusercontent.com")
	t.Setenv("GOOGLE_OAUTH_CLIENT_SECRET", "edge-test-secret")
	t.Setenv("GOOGLE_OAUTH_RELAY_URL", "https://relay.example/google/callback")
	app := openEdgeApplication(t, filepath.Join(t.TempDir(), "central.db"))
	served := withHealth(app, nil)
	alex := issuer.Token(t, edgeAlex, edgeAudience)
	for _, host := range []string{"10.0.0.5", "tunnel.example"} {
		cookie := edgeSessionCookie(edgeRequest{host: host, path: "/MailClient/", assertion: alex}.send(served))
		if cookie == nil {
			t.Fatalf("%s: no session", host)
		}
		const action = "/api/accounts/oauth2/authorize"
		form := url.Values{"provider": {"gmail"}, "email_address": {"alex@mail.test"}, auth.CSRFFormFieldName: {csrfFor(t, app, cookie.Value, action)}}
		response := edgeRequest{method: http.MethodPost, host: host, path: "/MailClient" + action, assertion: alex,
			cookie: cookie.Value, origin: "https://" + host, body: form.Encode()}.send(served)
		location := leavingAddress(t, response)
		if location.Host != "accounts.google.com" {
			t.Fatalf("%s: authorize leads to %s", host, location)
		}
		_, encoded, _ := strings.Cut(location.Query().Get("state"), ".")
		callback, err := base64.RawURLEncoding.DecodeString(encoded)
		if want := "https://" + host + "/MailClient/auth/google/mailbox/callback"; err != nil || string(callback) != want {
			t.Fatalf("%s: relay state names %q, want %q", host, callback, want)
		}
	}
}

// csrfFor is the session's CSRF proof for a POST to action, read the way a
// page embeds it.
func csrfFor(t *testing.T, app *managedApplication, session, action string) string {
	t.Helper()
	return csrfForMethod(t, app, session, http.MethodPost, action)
}

func csrfForMethod(t *testing.T, app *managedApplication, session, method, action string) string {
	t.Helper()
	probe := app.auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, auth.CSRFToken(r.Context(), method, action))
	}))
	request := httptest.NewRequest(http.MethodGet, "/settings/security", nil)
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session})
	response := httptest.NewRecorder()
	probe.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.Len() == 0 {
		t.Fatalf("CSRF probe = %d", response.Code)
	}
	return response.Body.String()
}

// A restart keeps the browser's session: the same assertion finds it, and
// another identity's assertion still rebinds it.
func TestEdgeSessionSurvivesARestart(t *testing.T) {
	issuer := edgeEnvironment(t)
	path := filepath.Join(t.TempDir(), "central.db")
	first, err := newManagedApplication(t.Context(), path, 1)
	if err != nil {
		t.Fatal(err)
	}
	alex := issuer.Token(t, edgeAlex, edgeAudience)
	cookie := edgeSessionCookie(edgeRequest{host: "10.0.0.5", path: "/MailClient/", assertion: alex}.send(first))
	if cookie == nil {
		t.Fatal("no session before the restart")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := openEdgeApplication(t, path)
	kept := edgeRequest{host: "10.0.0.5", path: "/MailClient/", assertion: alex, cookie: cookie.Value}.send(second)
	if kept.Code != http.StatusOK || edgeSessionCookie(kept) != nil {
		t.Fatalf("after the restart = %d, new cookie %v", kept.Code, edgeSessionCookie(kept))
	}
	rebound := edgeRequest{host: "10.0.0.5", path: "/MailClient/", assertion: issuer.Token(t, edgeSam, edgeAudience), cookie: cookie.Value}.send(second)
	if sam := edgeSessionCookie(rebound); rebound.Code != http.StatusOK || sam == nil || sam.Value == cookie.Value {
		t.Fatalf("Sam with Alex's cookie after the restart = %d", rebound.Code)
	}
	session, err := second.auth.PeekSessionByToken(t.Context(), edgeSessionCookie(rebound).Value)
	if err != nil || session == nil || session.UserID != edgeSam {
		t.Fatalf("rebound session = %+v, %v", session, err)
	}
}
