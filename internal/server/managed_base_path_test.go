package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/handler/mcptest"
)

// Served under a base path, a managed Gofer answers its pages only under the
// path, with every root path in them and in its redirects moved under it,
// while the MCP server and its metadata stay at the root for Aura.
func TestManagedApplicationServesUnderTheBasePath(t *testing.T) {
	managedTestEnvironment(t)
	t.Setenv("GOFER_ADDR", "127.0.0.1:8097")
	t.Setenv("GOFER_BASE_URL", "http://127.0.0.1:8097/MailClient")
	issuer := mcptest.NewIssuer(t, "http://127.0.0.1:9080")
	t.Setenv("GOFER_MCP_ISSUER", issuer.Issuer)
	t.Setenv("GOFER_MCP_JWKS_URL", issuer.JWKSURL)
	t.Setenv("GOFER_MCP_AUDIENCES", "http://127.0.0.1:8097/mcp")
	app, err := newManagedApplication(t.Context(), filepath.Join(t.TempDir(), "central.db"), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8097"+path, nil))
		return recorder
	}

	if response := get("/MailClient"); response.Code != http.StatusPermanentRedirect || response.Header().Get("Location") != "/MailClient/" {
		t.Fatalf("bare path = %d %q", response.Code, response.Header().Get("Location"))
	}
	// Without a session, a page sends the browser to sign in, under the path.
	response := get("/MailClient/")
	if location := response.Header().Get("Location"); response.Code/100 != 3 || !strings.HasPrefix(location, "/MailClient/login") {
		t.Fatalf("home without a session = %d %q", response.Code, location)
	}
	page := get("/MailClient/setup")
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, `<meta name="gofer-base-path" content="/MailClient">`) ||
		!strings.Contains(body, `src="/MailClient/assets/js/basepath.js`) {
		t.Fatalf("setup page = %d %s", page.Code, body)
	}
	for _, outside := range []string{`src="/assets`, `href="/assets`, `action="/setup`} {
		if strings.Contains(body, outside) {
			t.Fatalf("setup page links outside the path with %s", outside)
		}
	}
	for _, cookie := range page.Header().Values("Set-Cookie") {
		if strings.Contains(cookie, "Path=/;") || strings.HasSuffix(cookie, "Path=/") {
			t.Fatalf("cookie for the whole site: %q", cookie)
		}
	}
	if response := get("/setup"); response.Code != http.StatusNotFound {
		t.Fatalf("page outside the path = %d", response.Code)
	}
	if response := get("/MailClient/assets/css/output.css"); response.Code == http.StatusOK && strings.Contains(response.Body.String(), `url("/assets`) {
		t.Fatal("stylesheet links outside the path")
	}

	// The admin API answers scripts under the path: without a token they get
	// its own refusal, not the sign-in page, and a browser's request from
	// another site is still refused.
	if response := get("/MailClient/api/admin/v1/users"); response.Code != http.StatusUnauthorized ||
		!strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("admin API without a token = %d %q %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	if response := get("/api/admin/v1/users"); response.Code != http.StatusNotFound {
		t.Fatalf("admin API outside the path = %d", response.Code)
	}
	crossSite := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8097/MailClient/api/admin/v1/users", nil)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	refused := httptest.NewRecorder()
	app.ServeHTTP(refused, crossSite)
	if refused.Code != http.StatusForbidden {
		t.Fatalf("cross-site admin API request = %d %s", refused.Code, refused.Body.String())
	}

	metadata := get("/.well-known/oauth-protected-resource/mcp")
	var resource struct {
		Resource string `json:"resource"`
	}
	if metadata.Code != http.StatusOK || json.Unmarshal(metadata.Body.Bytes(), &resource) != nil || resource.Resource != "http://127.0.0.1:8097/mcp" {
		t.Fatalf("resource metadata = %d %s", metadata.Code, metadata.Body.String())
	}
	unauthenticated := mcpRequestTo(app, "127.0.0.1:8097", "", managedMCPInitialize)
	if challenge := unauthenticated.Header().Get("WWW-Authenticate"); unauthenticated.Code != http.StatusUnauthorized ||
		!strings.Contains(challenge, `resource_metadata="http://127.0.0.1:8097/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("MCP without a token = %d %q", unauthenticated.Code, challenge)
	}
	const subject = "5c1f0e7a-0000-4000-8000-000000000002"
	token := issuer.Token(t, subject, "http://127.0.0.1:8097/mcp")
	if response := mcpRequestTo(app, "127.0.0.1:8097", token, managedMCPInitialize); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"serverInfo"`) {
		t.Fatalf("MCP at the root = %d %s", response.Code, response.Body.String())
	}
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8097/MailClient/mcp", strings.NewReader(managedMCPInitialize))
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	app.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("MCP under the path = %d", recorder.Code)
	}
}
