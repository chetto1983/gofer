package httpguard

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func trustedHostsConfig(t *testing.T, trustedHosts string) (*Config, error) {
	t.Helper()
	t.Setenv("GOFER_ADDR", "0.0.0.0:8090")
	t.Setenv("GOFER_BASE_URL", "http://127.0.0.1:8097")
	t.Setenv("GOFER_ALLOW_UNAUTHENTICATED_REMOTE", "")
	t.Setenv("GOFER_ALLOWED_CIDRS", "")
	t.Setenv("GOFER_TRUSTED_PROXY_CIDRS", "")
	t.Setenv("GOFER_TRUSTED_HOSTS", trustedHosts)
	return LoadConfig()
}

// A host the administrator names passes the host check, as a service next
// to Gofer reaches it by its own name, and nothing more: requests a
// browser signs with the session cookie still have to come from Gofer's
// own address.
func TestTrustedHostsPassOnlyTheHostCheck(t *testing.T) {
	cfg, err := trustedHostsConfig(t, " aura-gofer:8090, ,")
	if err != nil {
		t.Fatal(err)
	}
	handler := cfg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	serve := func(method, host, path, origin string) int {
		request := httptest.NewRequest(method, "http://"+host+path, nil)
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	for _, test := range []struct {
		method, host, path, origin string
		want                       int
	}{
		{http.MethodPost, "aura-gofer:8090", MCPPath, "", http.StatusNoContent},
		{http.MethodGet, "aura-gofer:8090", "/", "", http.StatusNoContent},
		{http.MethodPost, "127.0.0.1:8097", MCPPath, "", http.StatusNoContent},
		{http.MethodPost, "aura-gofer:8091", MCPPath, "", http.StatusMisdirectedRequest},
		{http.MethodPost, "evil.example:8090", MCPPath, "", http.StatusMisdirectedRequest},
		{http.MethodPost, "aura-gofer", MCPPath, "", http.StatusMisdirectedRequest},
		{http.MethodPost, "aura-gofer:8090", "/api/settings/ui", "http://aura-gofer:8090", http.StatusForbidden},
		{http.MethodPost, "127.0.0.1:8097", "/api/settings/ui", "http://aura-gofer:8090", http.StatusForbidden},
		{http.MethodPost, "127.0.0.1:8097", "/api/settings/ui", "http://127.0.0.1:8097", http.StatusNoContent},
	} {
		if got := serve(test.method, test.host, test.path, test.origin); got != test.want {
			t.Errorf("%s %s%s origin %q: status %d, want %d", test.method, test.host, test.path, test.origin, got, test.want)
		}
	}
}

func TestTrustedHostsUnsetTrustsNoOtherHost(t *testing.T) {
	cfg, err := trustedHostsConfig(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.trustsHost("aura-gofer:8090") {
		t.Fatal("an unnamed host is trusted")
	}
}

func TestTrustedHostsRejectMalformedValues(t *testing.T) {
	for _, value := range []string{
		"aura-gofer",
		"http://aura-gofer:8090",
		"aura-gofer:8090/mcp",
		"aura-gofer:notaport",
		"aura-gofer:0",
		"aura-gofer:70000",
		":8090",
		"user@aura-gofer:8090",
		"aura gofer:8090",
		"aura-gofer:8090,evil",
	} {
		if _, err := trustedHostsConfig(t, value); err == nil {
			t.Errorf("GOFER_TRUSTED_HOSTS=%q accepted", value)
		}
	}
}
