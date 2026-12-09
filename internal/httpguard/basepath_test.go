package httpguard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testBasePathURL = "https://mail.example.test/MailClient"

func basePathConfig(t *testing.T, baseURL string) *Config {
	t.Helper()
	cfg, err := newConfig("127.0.0.1:8090", baseURL, false)
	if err != nil {
		t.Fatalf("newConfig(%q) error = %v", baseURL, err)
	}
	return cfg
}

func TestValidateBaseURLAcceptsCleanPath(t *testing.T) {
	for _, tc := range []struct{ raw, baseURL, basePath string }{
		{"https://h/MailClient", "https://h/MailClient", "/MailClient"},
		{"https://h/MailClient/", "https://h/MailClient", "/MailClient"},
		{"https://h/a/b-c_d.e~f", "https://h/a/b-c_d.e~f", "/a/b-c_d.e~f"},
		{"https://h/", "https://h", ""},
		{"https://h", "https://h", ""},
	} {
		cfg := basePathConfig(t, tc.raw)
		if cfg.BaseURL != tc.baseURL || cfg.BasePath() != tc.basePath {
			t.Errorf("%q: BaseURL, BasePath = %q, %q, want %q, %q", tc.raw, cfg.BaseURL, cfg.BasePath(), tc.baseURL, tc.basePath)
		}
	}
	for _, raw := range []string{
		"https://h/a/../b",
		"https://h/a/./b",
		"https://h/MailClient?x=1",
		"https://h/MailClient#top",
		"https://h//",
		"https://h//MailClient",
		"https://h/a//b",
		"https://h/Mail$Client",
		"https://h/Mail%20Client",
		"https://h/%4DailClient",
		"https://h/Mail Client",
	} {
		if _, err := newConfig("127.0.0.1:8090", raw, false); err == nil {
			t.Errorf("newConfig(%q) accepted an unclean base path", raw)
		}
	}
}

func TestPublicURLIsTheBaseURL(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/settings", nil)
	if got := basePathConfig(t, testBasePathURL).PublicURL(r); got != testBasePathURL {
		t.Fatalf("PublicURL = %q, want %q", got, testBasePathURL)
	}
	if got := basePathConfig(t, "https://mail.example.test/").PublicURL(nil); got != "https://mail.example.test" {
		t.Fatalf("PublicURL at the root = %q", got)
	}
}

// seen is the request a handler got, after the base path was taken off.
type seen struct {
	called        bool
	path, rawPath string
	escaped       string
}

func recordingHandler(got *seen, headers map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.called, got.path, got.rawPath, got.escaped = true, r.URL.Path, r.URL.RawPath, r.URL.EscapedPath()
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(http.StatusOK)
	})
}

func TestBasePathStripsAndRefusesOutside(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	for _, tc := range []struct {
		name, target string
		status       int
		wantPath     string
		wantEscaped  string
		wantLocation string
	}{
		{name: "under the path", target: "/MailClient/folder/inbox", status: 200, wantPath: "/folder/inbox"},
		{name: "the path's root", target: "/MailClient/", status: 200, wantPath: "/"},
		{name: "outside the path", target: "/folder/inbox", status: 404},
		{name: "the site's root", target: "/", status: 404},
		{name: "the bare path", target: "/MailClient", status: 308, wantLocation: "/MailClient/"},
		{name: "the bare path with a query", target: "/MailClient?mailto=a%40example.com", status: 308, wantLocation: "/MailClient/?mailto=a%40example.com"},
		{name: "a longer first segment", target: "/MailClientX", status: 404},
		{name: "a longer first segment with more", target: "/MailClientX/folder", status: 404},
		{name: "a dot segment leaving the path", target: "/MailClient/../x", status: 404},
		{name: "a dot segment staying inside", target: "/MailClient/a/../b", status: 200, wantPath: "/a/../b"},
		{name: "an escaped slash", target: "/MailClient/a%2Fb/c", status: 200, wantPath: "/a/b/c", wantEscaped: "/a%2Fb/c"},
		{name: "an escaped prefix", target: "/%4DailClient/x", status: 404},
		{name: "a doubled path", target: "/MailClient/MailClient/x", status: 200, wantPath: "/MailClient/x"},
		{name: "MCP under the path", target: "/MailClient/mcp", status: 404},
		{name: "MCP metadata under the path", target: "/MailClient/.well-known/oauth-protected-resource/mcp", status: 404},
		{name: "health under the path", target: "/MailClient/healthz", status: 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got seen
			rec := httptest.NewRecorder()
			cfg.ServeUnderBasePath(recordingHandler(&got, nil)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.target, nil))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if got.called != (tc.status == 200) {
				t.Fatalf("handler called = %v for status %d", got.called, tc.status)
			}
			if got.called && got.path != tc.wantPath {
				t.Fatalf("handler path = %q, want %q", got.path, tc.wantPath)
			}
			if tc.wantEscaped != "" && got.escaped != tc.wantEscaped {
				t.Fatalf("handler escaped path = %q (raw %q), want %q", got.escaped, got.rawPath, tc.wantEscaped)
			}
			if location := rec.Header().Get("Location"); location != tc.wantLocation {
				t.Fatalf("Location = %q, want %q", location, tc.wantLocation)
			}
		})
	}
}

// Only Aura dials the MCP server, its metadata and the health check, so
// they stay at Gofer's root, and their answers are not rewritten.
func TestBasePathServesRootExemptionsUnchanged(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	for _, target := range []string{
		"/mcp", "/mcp/",
		"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-authorization-server", "/.well-known/oauth-authorization-server/mcp",
		"/healthz",
	} {
		var got seen
		rec := httptest.NewRecorder()
		handler := recordingHandler(&got, map[string]string{"Location": "/settings", "Set-Cookie": "a=b; Path=/"})
		cfg.ServeUnderBasePath(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if !got.called || got.path != target {
			t.Fatalf("%s: handler called = %v with %q", target, got.called, got.path)
		}
		if rec.Header().Get("Location") != "/settings" || rec.Header().Get("Set-Cookie") != "a=b; Path=/" {
			t.Fatalf("%s: headers rewritten: %v", target, rec.Header())
		}
	}
}

func TestBasePathRewritesHeaders(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	for _, tc := range []struct{ name, header, value, want string }{
		{"a redirect", "Location", "/settings", "/MailClient/settings"},
		{"a redirect with a query", "Location", "/folder/inbox?page=2", "/MailClient/folder/inbox?page=2"},
		{"a redirect already under the path", "Location", "/MailClient/settings", "/MailClient/settings"},
		{"a redirect to another site", "Location", "https://accounts.google.com/o/oauth2/auth?x=1", "https://accounts.google.com/o/oauth2/auth?x=1"},
		{"a scheme-relative redirect", "Location", "//accounts.example.com/x", "//accounts.example.com/x"},
		{"an htmx redirect", "HX-Redirect", "/login", "/MailClient/login"},
		{"an htmx pushed address", "HX-Push-Url", "/folder/sent", "/MailClient/folder/sent"},
		{"an htmx push turned off", "HX-Push-Url", "false", "false"},
		{"an htmx replaced address", "HX-Replace-Url", "/settings/accounts", "/MailClient/settings/accounts"},
		{"an htmx location", "HX-Location", "/settings", "/MailClient/settings"},
		{"an htmx location in JSON", "HX-Location", `{"path":"/settings/accounts","target":"#main"}`, `{"path":"/MailClient/settings/accounts","target":"#main"}`},
		{"a refresh", "Refresh", "0; url=/login", "0; url=/MailClient/login"},
		{"a content location", "Content-Location", "/api/x", "/MailClient/api/x"},
		{"a cookie at the root", "Set-Cookie", "gofer_session=abc; Path=/; HttpOnly; SameSite=Lax", "gofer_session=abc; Path=/MailClient; HttpOnly; SameSite=Lax"},
		{"a cookie on a page", "Set-Cookie", "gofer_passkey=abc; Path=/login; Secure", "gofer_passkey=abc; Path=/MailClient/login; Secure"},
		{"a cookie without a path", "Set-Cookie", "a=b; HttpOnly", "a=b; HttpOnly"},
		{"the report address", "Content-Security-Policy", PagePolicy, strings.Replace(PagePolicy, "report-uri /api/csp-report", "report-uri /MailClient/api/csp-report", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, write := range []string{"WriteHeader", "Write", "nothing"} {
				rec := httptest.NewRecorder()
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set(tc.header, tc.value)
					switch write {
					case "WriteHeader":
						w.WriteHeader(http.StatusSeeOther)
					case "Write":
						_, _ = w.Write([]byte("ok"))
					}
				})
				cfg.ServeUnderBasePath(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/MailClient/x", nil))
				if got := rec.Header().Get(tc.header); got != tc.want {
					t.Fatalf("after %s: %s = %q, want %q", write, tc.header, got, tc.want)
				}
			}
		})
	}
}

func TestBasePathRewritesEveryCookie(t *testing.T) {
	cfg := basePathConfig(t, testBasePathURL)
	rec := httptest.NewRecorder()
	cfg.ServeUnderBasePath(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "one", Value: "1", Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "two", Value: "2", Path: "/settings/security"})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/MailClient/x", nil))
	got := rec.Header().Values("Set-Cookie")
	if len(got) != 2 || got[0] != "one=1; Path=/MailClient" || got[1] != "two=2; Path=/MailClient/settings/security" {
		t.Fatalf("Set-Cookie = %q", got)
	}
	if rec.Header().Get("Location") != "/MailClient/login" {
		t.Fatalf("Location = %q", rec.Header().Get("Location"))
	}
}

func TestBasePathAtTheRootChangesNothing(t *testing.T) {
	cfg := basePathConfig(t, "https://mail.example.test")
	var got seen
	handler := recordingHandler(&got, map[string]string{"Location": "/settings"})
	rec := httptest.NewRecorder()
	cfg.ServeUnderBasePath(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/folder/inbox", nil))
	if got.path != "/folder/inbox" || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("path %q, Location %q", got.path, rec.Header().Get("Location"))
	}
}
