package handler

import (
	"context"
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
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// A managed Gofer whose MCP server trusts an issuer's tokens, as an
// assistant hosting Gofer for its users mounts it.

const (
	managedMCPIssuer = "http://127.0.0.1:9080"
	managedMCPAlex   = "5c1f0e7a-0000-4000-8000-000000000001"
	managedMCPSam    = "5c1f0e7a-0000-4000-8000-000000000002"
)

// managedMCPAudiences are the addresses the MCP server is reached at: from
// the machine running it and from the services next to it.
var managedMCPAudiences = []string{
	"http://127.0.0.1:8097/mcp", "http://127.0.0.1:8097/mcp/",
	"http://aura-gofer:8090/mcp", "http://aura-gofer:8090/mcp/",
}

// mcpTestIssuer signs tokens with an Ed25519 key it publishes as a JWKS.
type mcpTestIssuer struct {
	key     ed25519.PrivateKey
	kid     string
	jwksURL string
}

func newMCPTestIssuer(t *testing.T) *mcpTestIssuer {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &mcpTestIssuer{key: private, kid: "test-key"}
	jwks, err := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA", "kid": issuer.kid,
		"x": base64.RawURLEncoding.EncodeToString(public),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(srv.Close)
	issuer.jwksURL = srv.URL + "/oauth/jwks"
	return issuer
}

// claims are a valid token's claims for subject and audience.
func (i *mcpTestIssuer) claims(subject, audience string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss": managedMCPIssuer, "sub": subject, "aud": audience, "scope": mcpExternalScope,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
	}
}

// sign signs claims with the issuer's key.
func (i *mcpTestIssuer) sign(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	token.Header["kid"] = i.kid
	raw, err := token.SignedString(i.key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// token is a valid token for subject, naming audience.
func (i *mcpTestIssuer) token(t *testing.T, subject, audience string) string {
	return i.sign(t, i.claims(subject, audience))
}

type managedMCPFixture struct {
	h        *Handler
	system   *storage.DB
	accounts *config.UserAccountStore
	server   *httptest.Server
	issuer   *mcpTestIssuer
}

// newManagedMCPFixture serves a managed Gofer's routes, MCP included, for a
// test issuer whose tokens may name audiences (managedMCPAudiences when
// none are given).
func newManagedMCPFixture(t *testing.T, audiences ...string) *managedMCPFixture {
	t.Helper()
	issuer := newMCPTestIssuer(t)
	if len(audiences) == 0 {
		audiences = managedMCPAudiences
	}
	f := newManagedMCPServer(t, &MCPExternalIssuer{Issuer: managedMCPIssuer, JWKSURL: issuer.jwksURL, Audiences: audiences})
	f.issuer = issuer
	return f
}

// newManagedMCPServer mounts the routes the way managed startup does, with
// issuer trusted by the MCP server (nil: none).
func newManagedMCPServer(t *testing.T, issuer *MCPExternalIssuer) *managedMCPFixture {
	t.Helper()
	f := &managedMCPFixture{}
	var err error
	f.system, err = storage.New(filepath.Join(t.TempDir(), "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.system.Close() })
	stores, err := storage.NewUserStores(f.system, storage.UserStoreOptions{MaxOpen: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := stores.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	routing, err := storage.NewAccountRouting(stores)
	if err != nil {
		t.Fatal(err)
	}
	f.accounts, err = config.NewUserAccountStore(routing, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.NewManager(&auth.Config{Enabled: true, Mode: auth.ModeManaged, BaseURL: "http://aura-gofer:8090"}, f.system)
	ctx, cancel := context.WithCancel(t.Context())
	syncer := mail.NewSyncOrchestrator(f.system, nil, nil, nil)
	imap, err := mail.NewUserIMAP(ctx, f.accounts, store.NewBlobStore(t.TempDir()), syncer.Events())
	if err != nil {
		t.Fatal(err)
	}
	// New installs its database's DAV server check for the whole package;
	// put the previous one back so later tests don't use a closed database.
	previousPolicy := davServerPolicy.Load()
	t.Cleanup(func() { davServerPolicy.Store(previousPolicy) })
	f.h = New(f.system, nil, syncer, imap.Blobs(), manager, "")
	t.Cleanup(func() {
		cancel()
		imap.Wait()
		f.h.WaitUserContactBackfills()
		f.h.WaitUserDeletions()
		f.h.WaitAvatarWorkers()
	})
	mux := http.NewServeMux()
	if err := f.h.RegisterUserStorageRoutes(ctx, mux, routing, UserStorageOptions{Accounts: f.accounts, IMAP: imap}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.RegisterManagedMCPRoutes(ctx, mux, issuer); err != nil {
		t.Fatal(err)
	}
	f.server = httptest.NewServer(manager.Middleware(mux))
	t.Cleanup(f.server.Close)
	return f
}

// connect opens an MCP session with token.
func (f *managedMCPFixture) connect(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	return mcpConnect(t, f.server, token)
}

// session opens an MCP session as subject, with a token for the server's
// in-network address.
func (f *managedMCPFixture) session(t *testing.T, subject string) *mcp.ClientSession {
	t.Helper()
	return f.connect(t, f.issuer.token(t, subject, "http://aura-gofer:8090/mcp"))
}

// postMCP sends a tools/list request with bearer and returns its status. It
// may run in its own goroutine, so a failed request is reported, not fatal.
func (f *managedMCPFixture) postMCP(t *testing.T, bearer string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

// userCount counts the users and sign-in identities Gofer has.
func (f *managedMCPFixture) userCount(t *testing.T) (users, identities int) {
	t.Helper()
	if err := f.system.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM auth_identities)`).Scan(&users, &identities); err != nil {
		t.Fatal(err)
	}
	return users, identities
}

func TestManagedMCPListsAccountsForAnAuraToken(t *testing.T) {
	f := newManagedMCPFixture(t)
	out, result := mcpCall[mcpListAccountsOut](t, f.session(t, managedMCPAlex), "list_accounts", nil)
	if result.IsError || out.Accounts == nil || len(out.Accounts) != 0 {
		t.Fatalf("list_accounts = %+v (%s)", out, mcpResultText(result))
	}
	var userType string
	var isAdmin int
	if err := f.system.Read().QueryRow(`SELECT user_type, is_admin FROM users WHERE id = ?`, managedMCPAlex).Scan(&userType, &isAdmin); err != nil || userType != "webmail" || isAdmin != 0 {
		t.Fatalf("user = %q admin %d, %v", userType, isAdmin, err)
	}
}

// list_accounts reads the token's user's own store: an account Alex adds
// shows for Alex, not for Sam.
func TestManagedMCPListsOnlyTheTokensUsersAccounts(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	if _, result := mcpCall[mcpListAccountsOut](t, alex, "list_accounts", nil); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	account, err := f.accounts.CreateAccount(t.Context(), managedMCPAlex, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: "alex", Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.ownedMailbox.withUserDB(t.Context(), managedMCPAlex, func(db *storage.DB) error {
		return db.PresetSharedMailboxes(t.Context(), account.ID, map[string]bool{"support@example.com": false})
	}); err != nil {
		t.Fatal(err)
	}
	out, result := mcpCall[mcpListAccountsOut](t, alex, "list_accounts", nil)
	if result.IsError || len(out.Accounts) != 1 || out.Accounts[0].ID != account.ID || out.Accounts[0].Email != "alex@example.com" ||
		len(out.Accounts[0].SharedMailboxesOff) != 1 || out.Accounts[0].SharedMailboxesOff[0] != "support@example.com" {
		t.Fatalf("Alex's accounts = %+v (%s)", out, mcpResultText(result))
	}
	out, result = mcpCall[mcpListAccountsOut](t, f.session(t, managedMCPSam), "list_accounts", nil)
	if result.IsError || len(out.Accounts) != 0 {
		t.Fatalf("Sam's accounts = %+v (%s)", out, mcpResultText(result))
	}
}

// Managed mode issues no Gofer tokens, so one is refused like any unknown
// bearer, and no user is created; so is a real one left in the central
// database from before the switch to managed mode.
func TestManagedMCPRefusesAGoferToken(t *testing.T) {
	f := newManagedMCPFixture(t)
	for _, bearer := range []string{"", "gofer_mcp_unknown", "not.a.jwt"} {
		if status := f.postMCP(t, bearer); status != http.StatusUnauthorized {
			t.Errorf("bearer %q: status %d, want 401", bearer, status)
		}
	}
	if users, _ := f.userCount(t); users != 0 {
		t.Fatalf("%d users created", users)
	}
	if _, err := f.verify(t, f.issuer.token(t, managedMCPAlex, "http://aura-gofer:8090/mcp")); err != nil {
		t.Fatal(err)
	}
	_, secret, err := f.system.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: managedMCPAlex, Name: "Before managed mode", Scopes: []string{MCPScopeMailRead}})
	if err != nil {
		t.Fatal(err)
	}
	if status := f.postMCP(t, secret); status != http.StatusUnauthorized {
		t.Fatalf("a Gofer token in the central database: status %d, want 401", status)
	}
}

// Without a trusted issuer, managed mode serves no MCP server, as before.
func TestManagedMCPIsOffWithoutAnIssuer(t *testing.T) {
	f := newManagedMCPServer(t, nil)
	if status := f.postMCP(t, ""); status != http.StatusNotFound {
		t.Fatalf("status %d, want 404", status)
	}
	resp, err := http.Get(f.server.URL + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("resource metadata served without an MCP server")
	}
}

// The resource metadata a 401 points to names the trusted issuer.
func TestManagedMCPResourceMetadataNamesTheIssuer(t *testing.T) {
	f := newManagedMCPFixture(t)
	resp, err := http.Get(f.server.URL + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var meta struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&meta) != nil {
		t.Fatalf("metadata status %d", resp.StatusCode)
	}
	if meta.Resource != "http://aura-gofer:8090/mcp" || len(meta.AuthorizationServers) != 1 || meta.AuthorizationServers[0] != managedMCPIssuer ||
		len(meta.ScopesSupported) != 1 || meta.ScopesSupported[0] != mcpExternalScope {
		t.Fatalf("metadata = %+v", meta)
	}
}
