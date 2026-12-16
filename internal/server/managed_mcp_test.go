package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/handler/mcptest"

	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const managedMCPInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

// A managed Gofer serves its MCP server through every middleware, and a
// token works once a policy gives its user AI access: until then it is
// refused, as on a server upgraded from before AI access was offered there.
func TestManagedApplicationServesMCPWhenAPolicyAllowsIt(t *testing.T) {
	managedTestEnvironment(t)
	app, err := newManagedApplication(t.Context(), filepath.Join(t.TempDir(), "central.db"), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	central := app.storage.central
	const userID = "5c1f0e7a-0000-4000-8000-000000000001"
	if _, err := central.Write().Exec(`INSERT INTO users (id, username, username_normalized, name, user_type) VALUES (?, 'alex', 'alex', 'Alex', 'webmail')`, userID); err != nil {
		t.Fatal(err)
	}
	_, secret, err := central.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: userID, Name: "Assistant", Scopes: []string{handler.MCPScopeAccounts}})
	if err != nil {
		t.Fatal(err)
	}
	if response := mcpRequestTo(app, "127.0.0.1:8090", "", managedMCPInitialize); response.Code != http.StatusUnauthorized || !strings.Contains(response.Header().Get("WWW-Authenticate"), "resource_metadata=") {
		t.Fatal("MCP server without a token", response.Code, response.Header())
	}
	if response := mcpRequestTo(app, "127.0.0.1:8090", secret, managedMCPInitialize); response.Code != http.StatusUnauthorized {
		t.Fatal("token while no policy allows AI access", response.Code, response.Body.String())
	}

	tx, err := central.Write().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := allowAIAccess(t.Context(), tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if response := mcpRequestTo(app, "127.0.0.1:8090", secret, managedMCPInitialize); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"serverInfo"`) {
		t.Fatal("token once a policy allows AI access", response.Code, response.Body.String())
	}
	// A tool runs through the managed routes: the user's own store has no
	// mailbox yet, and the route's refusal comes back as the tool's error.
	const syncAccounts = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sync_accounts","arguments":{}}}`
	if response := mcpRequestTo(app, "127.0.0.1:8090", secret, syncAccounts); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"isError":true`) ||
		!strings.Contains(response.Body.String(), "Connect an email account before syncing mail.") {
		t.Fatal("sync_accounts", response.Code, response.Body.String())
	}
}

// allowAIAccess turns AI access on in the Default policy.
func allowAIAccess(ctx context.Context, tx *sql.Tx) error {
	current, err := policy.Get(ctx, tx, policy.DefaultID)
	if err != nil {
		return err
	}
	_, err = policy.SetValues(ctx, tx, policy.DefaultID, current.Version, []policy.ValueChange{{Key: policy.AIAccess.Key, JSON: json.RawMessage(`true`)}}, "", time.Now())
	return err
}

// mcpRequest posts a JSON-RPC request to the MCP server with bearer.
func mcpRequest(app *managedApplication, bearer, body string) *httptest.ResponseRecorder {
	return mcpRequestTo(app, "127.0.0.1:8090", bearer, body)
}

// mcpRequestTo is mcpRequest addressed to host.
func mcpRequestTo(app http.Handler, host, bearer, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "http://"+host+"/mcp", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	recorder := httptest.NewRecorder()
	app.ServeHTTP(recorder, request)
	return recorder
}

// A managed Gofer serves its MCP server, through every middleware, and takes
// an issuer's tokens only when it trusts that issuer; such a token makes its
// user.
func TestManagedApplicationServesMCPForATrustedIssuer(t *testing.T) {
	managedTestEnvironment(t)
	t.Setenv("GOFER_SECRET_KEY", "")
	t.Setenv("GOFER_MCP_ISSUER", "")
	issuer := mcptest.NewIssuer(t, "http://127.0.0.1:9080")
	path := filepath.Join(t.TempDir(), "central.db")
	app, err := newManagedApplication(t.Context(), path, 1)
	if err != nil {
		t.Fatal(err)
	}
	untrusted := issuer.Token(t, "5c1f0e7a-0000-4000-8000-000000000002", "http://127.0.0.1:8090/mcp")
	if response := mcpRequest(app, untrusted, managedMCPInitialize); response.Code != http.StatusUnauthorized {
		t.Fatal("an issuer's token without trusting it", response.Code, response.Body.String())
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GOFER_MCP_ISSUER", issuer.Issuer)
	t.Setenv("GOFER_MCP_JWKS_URL", issuer.JWKSURL)
	t.Setenv("GOFER_MCP_AUDIENCES", "http://127.0.0.1:8090/mcp")
	app, err = newManagedApplication(t.Context(), path, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	response := mcpRequest(app, "", managedMCPInitialize)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Header().Get("WWW-Authenticate"), "resource_metadata=") {
		t.Fatal("MCP server without a token", response.Code, response.Header())
	}
	const subject = "5c1f0e7a-0000-4000-8000-000000000001"
	raw := issuer.Token(t, subject, "http://127.0.0.1:8090/mcp")
	if response := mcpRequest(app, raw, managedMCPInitialize); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"serverInfo"`) {
		t.Fatal("MCP server with a token", response.Code, response.Body.String())
	}
	user, err := app.auth.GetUserByID(t.Context(), subject)
	if err != nil || user == nil || user.IsAdmin {
		t.Fatalf("token's user = %#v, %v", user, err)
	}
	// A tool runs through the managed routes: the user's own store has no
	// mailbox yet, and the route's refusal comes back as the tool's error.
	const syncAccounts = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sync_accounts","arguments":{}}}`
	if response := mcpRequest(app, raw, syncAccounts); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"isError":true`) ||
		!strings.Contains(response.Body.String(), "Connect an email account before syncing mail.") {
		t.Fatal("sync_accounts", response.Code, response.Body.String())
	}
}

// A service next to Gofer reaches it by a name of its own, which the
// administrator lists in GOFER_TRUSTED_HOSTS: its requests reach the MCP
// server's token check, with no plain-HTTP LAN exception, while the base
// URL stays the address on the machine itself.
func TestManagedApplicationTrustsTheHostsTheAdministratorNames(t *testing.T) {
	managedTestEnvironment(t)
	t.Setenv("GOFER_SECRET_KEY", "")
	t.Setenv("GOFER_ADDR", "0.0.0.0:8090")
	t.Setenv("GOFER_BASE_URL", "http://127.0.0.1:8097")
	t.Setenv("GOFER_ALLOW_INSECURE_LAN", "")
	t.Setenv("GOFER_TRUSTED_HOSTS", "aura-gofer:8090")
	t.Setenv("GOFER_MCP_ISSUER", "http://127.0.0.1:9080")
	t.Setenv("GOFER_MCP_JWKS_URL", "http://aura:9080/oauth/jwks")
	t.Setenv("GOFER_MCP_AUDIENCES", "http://aura-gofer:8090/mcp,http://127.0.0.1:8097/mcp")
	app, err := newManagedApplication(t.Context(), filepath.Join(t.TempDir(), "central.db"), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	served := withHealth(app, app.ready)
	for host, want := range map[string]int{
		"aura-gofer:8090":   http.StatusUnauthorized,
		"127.0.0.1:8097":    http.StatusUnauthorized,
		"aura-gofer:8091":   http.StatusMisdirectedRequest,
		"evil.example:8090": http.StatusMisdirectedRequest,
	} {
		if response := mcpRequestTo(served, host, "", managedMCPInitialize); response.Code != want {
			t.Errorf("Host %s: status %d, want %d (%s)", host, response.Code, want, strings.TrimSpace(response.Body.String()))
		}
	}
	probe := httptest.NewRecorder()
	served.ServeHTTP(probe, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/healthz", nil))
	if probe.Code != http.StatusOK {
		t.Fatalf("health probe: status %d", probe.Code)
	}
}
