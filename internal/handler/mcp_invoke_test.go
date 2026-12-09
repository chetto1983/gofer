package handler

import (
	"net/http"
	"net/url"
	"testing"
)

// A tool's request fills its route's wildcards, escaped, and refuses to
// run with one left empty or unknown rather than reach another route.
func TestMCPRequestTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		in     mcpRequest
		want   string
		failed bool
	}{
		{"no wildcard", mcpRequest{Path: "/api/accounts"}, "/api/accounts", false},
		{"filled", mcpRequest{Path: "/api/accounts/{id}/identities/{identity}", PathValues: map[string]string{"id": "a1", "identity": "i1"}}, "/api/accounts/a1/identities/i1", false},
		{"escaped", mcpRequest{Path: "/api/folders/{id}/rename", PathValues: map[string]string{"id": "a/../b {c}"}}, "/api/folders/a%2F..%2Fb%20%7Bc%7D/rename", false},
		{"query kept", mcpRequest{Path: "/api/calendar/events/{id}?scope=one&at=2026", PathValues: map[string]string{"id": "e1"}}, "/api/calendar/events/e1?scope=one&at=2026", false},
		{"missing value", mcpRequest{Path: "/api/accounts/{id}/edit"}, "", true},
		{"empty value", mcpRequest{Path: "/api/accounts/{id}/edit", PathValues: map[string]string{"id": " "}}, "", true},
		{"unknown name", mcpRequest{Path: "/api/accounts/{id}/edit", PathValues: map[string]string{"id": "a1", "other": "x"}}, "", true},
		{"one of two missing", mcpRequest{Path: "/api/accounts/{id}/identities/{identity}", PathValues: map[string]string{"id": "a1"}}, "", true},
		{"dot", mcpRequest{Path: "/api/folders/{id}/rename", PathValues: map[string]string{"id": "."}}, "", true},
		{"dot dot", mcpRequest{Path: "/api/folders/{id}/rename", PathValues: map[string]string{"id": ".."}}, "", true},
	} {
		got, err := tc.in.target()
		if (err != nil) != tc.failed || got != tc.want {
			t.Errorf("%s: target() = %q, %v", tc.name, got, err)
		}
	}
}

// An id holding a slash stays one path value: the route it names gets it
// back whole, as a browser's escaped request would.
func TestMCPInvokeKeepsASlashInOneValue(t *testing.T) {
	mux := http.NewServeMux()
	var got string
	mux.HandleFunc("POST /api/folders/{id}/rename", func(w http.ResponseWriter, r *http.Request) { got = r.PathValue("id") })
	mux.HandleFunc("POST /api/folders/{id}/{rest...}", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "wrong route", http.StatusTeapot) })
	h := &Handler{}
	h.SetMCPDispatch(mux)
	resp, err := h.mcpInvoke(t.Context(), mcpRequest{Path: "/api/folders/{id}/rename", PathValues: map[string]string{"id": "Archive/2026"}})
	if err != nil || !resp.OK() || got != "Archive/2026" {
		t.Fatalf("status %d, id %q, %v", resp.Status, got, err)
	}
}

// A tool's request reaches its route with the headers a browser's would
// carry, and no mark of Gofer's own: nothing reads one, so a mark would only
// suggest a check that does not exist.
func TestMCPInvokeSendsNoHeaderOfItsOwn(t *testing.T) {
	mux := http.NewServeMux()
	var got http.Header
	mux.HandleFunc("POST /api/accounts/discover", func(w http.ResponseWriter, r *http.Request) { got = r.Header.Clone() })
	h := &Handler{}
	h.SetMCPDispatch(mux)
	if _, err := h.mcpInvoke(t.Context(), mcpRequest{Path: "/api/accounts/discover", Form: url.Values{"email_address": {"ines@example.com"}}}); err != nil {
		t.Fatal(err)
	}
	for name := range got {
		if name != "Accept" && name != "Content-Type" {
			t.Errorf("the route got header %s: %q", name, got.Get(name))
		}
	}
}
