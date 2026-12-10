package httpguard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testEdgeHeader   = "X-Aura-Identity"
	testEdgeAudience = "http://aura-gofer:8090/MailClient/edge"
)

// edgeConfig is the deployment behind Aura's edge: one base URL for every
// address the cockpit is reached at, and the Compose name for /mcp.
func edgeConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := newConfig("0.0.0.0:8090", "https://localhost/MailClient", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.trustedHosts, err = parseTrustedHosts("aura-gofer:8090", cfg.baseOrigin.scheme); err != nil {
		t.Fatal(err)
	}
	if err := cfg.setEdgeIdentity(testEdgeHeader, testEdgeAudience); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// guarded sends a POST for host through the guard, asserted by the edge
// or not, with origin as its Origin, and returns the status.
func guarded(cfg *Config, host, origin string, asserted bool) int {
	handler := cfg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodPost, "http://"+host+"/settings", strings.NewReader("x"))
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if asserted {
		request = WithEdgeAsserted(request)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response.Code
}

func TestEdgeModeOriginMustMatchRequestHost(t *testing.T) {
	cfg := edgeConfig(t)
	for _, tc := range []struct {
		host, origin string
		want         int
	}{
		{"10.0.0.5", "https://10.0.0.5", http.StatusNoContent},
		{"10.0.0.5", "https://tunnel.example", http.StatusForbidden},
		{"tunnel.example", "https://tunnel.example", http.StatusNoContent},
		{"tunnel.example", "http://tunnel.example", http.StatusForbidden},
		{"10.0.0.5", "https://localhost", http.StatusForbidden},
		// The base URL's own host, reached through the edge, keeps its scheme.
		{"localhost", "https://localhost", http.StatusNoContent},
		{"10.0.0.5:8443", "https://10.0.0.5:8443", http.StatusNoContent},
		{"10.0.0.5:8443", "https://10.0.0.5", http.StatusForbidden},
	} {
		if got := guarded(cfg, tc.host, tc.origin, true); got != tc.want {
			t.Errorf("Host %s, Origin %s: %d, want %d", tc.host, tc.origin, got, tc.want)
		}
	}
}

func TestEdgeModeRefererMustMatchRequestHost(t *testing.T) {
	cfg := edgeConfig(t)
	handler := cfg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for referer, want := range map[string]int{
		"https://tunnel.example/MailClient/settings": http.StatusNoContent,
		"https://10.0.0.5/MailClient/settings":       http.StatusForbidden,
	} {
		request := WithEdgeAsserted(httptest.NewRequest(http.MethodPost, "http://tunnel.example/settings", nil))
		request.Header.Set("Referer", referer)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Errorf("Referer %s: %d, want %d", referer, response.Code, want)
		}
	}
}

// Without an assertion, only the names that never came through the edge
// pass the Host check: the loopback names, the admin door, on any port, and
// GOFER_TRUSTED_HOSTS.
func TestEdgeModeHostCheckWithoutAssertion(t *testing.T) {
	cfg := edgeConfig(t)
	for host, want := range map[string]bool{
		"127.0.0.1:8097": true, "localhost:8097": true, "[::1]:8097": true, "127.0.0.1": true,
		"aura-gofer:8090": true,
		"10.0.0.5":        false, "tunnel.example": false, "aura-gofer:8091": false, "evil.example:8090": false,
	} {
		request := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
		if got := cfg.trustsRequestHost(request); got != want {
			t.Errorf("Host %s without an assertion: trusted %v, want %v", host, got, want)
		}
	}
}

// An asserted request is trusted on any well-formed host, and on nothing
// a host name cannot be.
func TestEdgeModeAssertedHostMustBeWellFormed(t *testing.T) {
	cfg := edgeConfig(t)
	for host, want := range map[string]bool{
		"10.0.0.5": true, "Tunnel.Example": true, "[fe80::1]:443": true, "a-b.example:8443": true,
		"bad_host.example": false, "evil.example:0": false, "-lead.example": false,
	} {
		request := WithEdgeAsserted(httptest.NewRequest(http.MethodGet, "http://placeholder/", nil))
		request.Host = host
		if got := cfg.trustsRequestHost(request); got != want {
			t.Errorf("asserted Host %q: trusted %v, want %v", host, got, want)
		}
	}
}

func TestEdgeModeLoopbackIsAdminDoor(t *testing.T) {
	cfg := edgeConfig(t)
	door := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8097/", nil)
	if got := cfg.PublicOrigin(door); got != "http://127.0.0.1:8097" {
		t.Fatalf("admin door origin = %q", got)
	}
	if got := cfg.PublicURL(door); got != "http://127.0.0.1:8097/MailClient" {
		t.Fatalf("admin door URL = %q", got)
	}
	if got := guarded(cfg, "127.0.0.1:8097", "http://127.0.0.1:8097", false); got != http.StatusNoContent {
		t.Fatalf("admin door, its own origin: %d", got)
	}
	if got := guarded(cfg, "127.0.0.1:8097", "https://localhost", false); got != http.StatusForbidden {
		t.Fatalf("admin door, the base URL's origin: %d", got)
	}
	if got := guarded(cfg, "10.0.0.5", "https://10.0.0.5", false); got != http.StatusMisdirectedRequest {
		t.Fatalf("a LAN address with no assertion: %d", got)
	}
}

func TestEdgeModePublicURLFollowsTheAssertedHost(t *testing.T) {
	cfg := edgeConfig(t)
	request := WithEdgeAsserted(httptest.NewRequest(http.MethodGet, "http://tunnel.example/", nil))
	if got := cfg.PublicURL(request); got != "https://tunnel.example/MailClient" {
		t.Fatalf("PublicURL = %q", got)
	}
	request.Host = "10.0.0.5:8443"
	if got := cfg.PublicOrigin(request); got != "https://10.0.0.5:8443" {
		t.Fatalf("PublicOrigin = %q", got)
	}
	// Aura's own calls to /mcp and links made outside a request keep the base URL.
	if got := cfg.PublicURL(httptest.NewRequest(http.MethodPost, "http://aura-gofer:8090/mcp", nil)); got != "https://localhost/MailClient" {
		t.Fatalf("PublicURL for /mcp = %q", got)
	}
	if got := cfg.PublicURL(nil); got != "https://localhost/MailClient" {
		t.Fatalf("PublicURL(nil) = %q", got)
	}
}

func TestPublicURLWithoutEdgeIsTheBaseURL(t *testing.T) {
	cfg, err := newConfig("0.0.0.0:8090", "https://mail.example/MailClient", false)
	if err != nil {
		t.Fatal(err)
	}
	request := WithEdgeAsserted(httptest.NewRequest(http.MethodGet, "http://elsewhere.example/", nil))
	if got := cfg.PublicURL(request); got != "https://mail.example/MailClient" {
		t.Fatalf("PublicURL = %q", got)
	}
	if got := cfg.PublicOrigin(request); got != "https://mail.example" {
		t.Fatalf("PublicOrigin = %q", got)
	}
}

func TestEdgeIdentitySettings(t *testing.T) {
	for _, tc := range []struct {
		header, audience string
		ok               bool
	}{
		{"", "", true},
		{"X-Aura-Identity", testEdgeAudience, true},
		{"x-aura-identity", "https://gofer.example/edge", true},
		{"X-Aura-Identity", "", false},
		{"", testEdgeAudience, false},
		{"X-Aura-Identity", "aura-gofer:8090/edge", false},
		{"X-Aura-Identity", "ftp://aura-gofer/edge", false},
		{"X Aura", testEdgeAudience, false},
		{"X-Aura-Identity:", testEdgeAudience, false},
	} {
		cfg, err := newConfig("0.0.0.0:8090", "https://localhost/MailClient", false)
		if err != nil {
			t.Fatal(err)
		}
		err = cfg.setEdgeIdentity(tc.header, tc.audience)
		if (err == nil) != tc.ok {
			t.Errorf("header %q, audience %q: error %v, want ok=%v", tc.header, tc.audience, err, tc.ok)
		}
		if err == nil && tc.header != "" && cfg.EdgeIdentityHeader() != http.CanonicalHeaderKey(tc.header) {
			t.Errorf("header %q read as %q", tc.header, cfg.EdgeIdentityHeader())
		}
	}
}

func TestSignedFileRequestIsOnlyAReadOfACleanSignedPath(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/api/message-file/inline/7/logo.png", true},
		{http.MethodHead, "/api/message-file/web/7/0123abcd", true},
		{http.MethodPost, "/api/message-file/inline/7/logo.png", false},
		{http.MethodGet, "/api/message-file/../email/7", false},
		{http.MethodGet, "/api/message-file//inline/7/logo.png", false},
		{http.MethodGet, "/api/inline-content/7/logo.png", false},
		{http.MethodGet, "/API/message-file/inline/7/logo.png", false},
	} {
		request := httptest.NewRequest(tc.method, "http://10.0.0.5/", nil)
		request.URL.Path = tc.path
		if got := SignedFileRequest(request); got != tc.want {
			t.Errorf("%s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestEventStreamByPathOrAccept(t *testing.T) {
	for _, tc := range []struct {
		path, accept string
		want         bool
	}{
		{"/api/events", "", true},
		{"/api/admin/events", "", true},
		{"/calendar/live", "text/event-stream", true},
		{"/", "text/html,application/xhtml+xml", false},
	} {
		request := httptest.NewRequest(http.MethodGet, "http://10.0.0.5"+tc.path, nil)
		request.Header.Set("Accept", tc.accept)
		if got := EventStream(request); got != tc.want {
			t.Errorf("%s (%q) = %v, want %v", tc.path, tc.accept, got, tc.want)
		}
	}
}
