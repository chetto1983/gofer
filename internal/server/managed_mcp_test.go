package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// mcpRequest posts a JSON-RPC request to the MCP server with bearer.
func mcpRequest(app *managedApplication, bearer, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8090/mcp", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	recorder := httptest.NewRecorder()
	app.ServeHTTP(recorder, request)
	return recorder
}

const managedMCPInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

// A managed Gofer serves its MCP server, through every middleware, only when
// it trusts an issuer, and a token from that issuer makes its user.
func TestManagedApplicationServesMCPForATrustedIssuer(t *testing.T) {
	managedTestEnvironment(t)
	t.Setenv("GOFER_SECRET_KEY", "")
	t.Setenv("GOFER_MCP_ISSUER", "")
	path := filepath.Join(t.TempDir(), "central.db")
	app, err := newManagedApplication(t.Context(), path, 1)
	if err != nil {
		t.Fatal(err)
	}
	if response := mcpRequest(app, "", managedMCPInitialize); response.Code != http.StatusNotFound {
		t.Fatal("MCP server without an issuer", response.Code, response.Body.String())
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwks, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "kid": "k", "x": base64.RawURLEncoding.EncodeToString(public)}}})
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(jwks) }))
	t.Cleanup(keys.Close)
	t.Setenv("GOFER_MCP_ISSUER", "http://127.0.0.1:9080")
	t.Setenv("GOFER_MCP_JWKS_URL", keys.URL)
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
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": "http://127.0.0.1:9080", "sub": subject, "aud": "http://127.0.0.1:8090/mcp", "scope": "mcp:tools",
		"exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	token.Header["kid"] = "k"
	raw, err := token.SignedString(private)
	if err != nil {
		t.Fatal(err)
	}
	if response := mcpRequest(app, raw, managedMCPInitialize); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"serverInfo"`) {
		t.Fatal("MCP server with a token", response.Code, response.Body.String())
	}
	user, err := app.auth.GetUserByID(t.Context(), subject)
	if err != nil || user == nil || user.IsAdmin {
		t.Fatalf("token's user = %#v, %v", user, err)
	}
}
