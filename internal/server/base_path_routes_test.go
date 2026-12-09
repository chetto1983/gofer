package server

import (
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The base path's first segment must not start any of Gofer's routes: Gofer
// would take the links to that route for links already under the path and
// leave them outside it. Aura serves Gofer under /MailClient.
func TestNoRouteStartsWithTheBasePath(t *testing.T) {
	managedTestEnvironment(t)
	t.Setenv("GOFER_BASE_URL", "http://127.0.0.1:8090/MailClient")
	app, err := newManagedApplication(t.Context(), filepath.Join(t.TempDir(), "central.db"), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	managed := http.NewServeMux()
	app.mailbox.RegisterAuthenticationRoutes(managed)
	app.mailbox.RegisterAdministrationRoutes(managed)

	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	shared := http.NewServeMux()
	registerSharedRoutes(shared, handler.New(db, nil, nil, nil, auth.NewManager(&auth.Config{BaseURL: "http://127.0.0.1:8090"}, db), ""), http.NotFoundHandler())

	segments := map[string]string{}
	for _, mux := range []*http.ServeMux{managed, shared} {
		for _, pattern := range serveMuxPatterns(t, mux) {
			path := pattern
			if _, rest, ok := strings.Cut(pattern, " "); ok {
				path = rest
			}
			first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
			segments[first] = pattern
		}
	}
	// The check can find a collision: these are some of Gofer's own.
	for _, taken := range []string{"api", "assets", "setup", "login", "admin", "webhooks"} {
		if segments[taken] == "" {
			t.Errorf("no route starts with %q; the route list is incomplete", taken)
		}
	}
	segment := strings.TrimPrefix(app.httpConfig.BasePath(), "/")
	for first, pattern := range segments {
		if first == segment || (strings.HasPrefix(first, "{") && first != "{$}") {
			t.Errorf("route %q takes the base path %s", pattern, app.httpConfig.BasePath())
		}
	}
	if segment != "MailClient" {
		t.Fatalf("base path segment = %q", segment)
	}
}

// serveMuxPatterns lists the patterns registered on mux. A ServeMux has no
// method for it, so this reads the index it keeps to find conflicting
// patterns (net/http routing_index.go). If that changes, the test fails
// instead of passing on an empty list.
func serveMuxPatterns(t *testing.T, mux *http.ServeMux) []string {
	t.Helper()
	index := reflect.ValueOf(mux).Elem().FieldByName("index")
	segments, multis := index.FieldByName("segments"), index.FieldByName("multis")
	if !segments.IsValid() || segments.Kind() != reflect.Map || !multis.IsValid() || multis.Kind() != reflect.Slice {
		t.Fatal("net/http's ServeMux no longer keeps its routing index; update serveMuxPatterns")
	}
	seen := map[string]bool{}
	add := func(pattern reflect.Value) {
		if str := pattern.Elem().FieldByName("str"); str.IsValid() && str.Kind() == reflect.String {
			seen[str.String()] = true
		}
	}
	for _, key := range segments.MapKeys() {
		patterns := segments.MapIndex(key)
		for i := range patterns.Len() {
			add(patterns.Index(i))
		}
	}
	for i := range multis.Len() {
		add(multis.Index(i))
	}
	if len(seen) == 0 {
		t.Fatal("no routes found in the ServeMux")
	}
	patterns := make([]string, 0, len(seen))
	for pattern := range seen {
		patterns = append(patterns, pattern)
	}
	return patterns
}
