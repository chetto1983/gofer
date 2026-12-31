package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/handler/mcptest"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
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

type managedMCPFixture struct {
	h        *Handler
	system   *storage.DB
	accounts *config.UserAccountStore
	server   *httptest.Server
	issuer   *mcptest.Issuer
	// mux holds the routes, without the middleware the server wraps them in.
	mux *http.ServeMux
	// stop shuts the server and its stores down, once; a test that opens
	// the same directory again calls it first.
	stop func()
	// imap is the routes' mail service, for tests of what they decide.
	imap *mail.UserIMAP
}

// managedServerOptions shape openManagedServer. dir holds the system
// database and the per-user stores; with instanceSecret the instance routes
// are mounted, with the mailbox credentials they need.
type managedServerOptions struct {
	dir            string
	instanceSecret string
}

// newManagedMCPFixture serves a managed Gofer's routes, MCP included, for a
// test issuer whose tokens may name audiences (managedMCPAudiences when
// none are given).
func newManagedMCPFixture(t *testing.T, audiences ...string) *managedMCPFixture {
	t.Helper()
	issuer := mcptest.NewIssuer(t, managedMCPIssuer)
	if len(audiences) == 0 {
		audiences = managedMCPAudiences
	}
	f := newManagedMCPServer(t, &MCPExternalIssuer{Issuer: managedMCPIssuer, JWKSURL: issuer.JWKSURL, Audiences: audiences})
	f.issuer = issuer
	return f
}

// newManagedMCPServer mounts the routes the way managed startup does, with
// issuer trusted by the MCP server (nil: none).
func newManagedMCPServer(t *testing.T, issuer *MCPExternalIssuer) *managedMCPFixture {
	t.Helper()
	return openManagedServer(t, issuer, managedServerOptions{dir: t.TempDir()})
}

func openManagedServer(t *testing.T, issuer *MCPExternalIssuer, options managedServerOptions) *managedMCPFixture {
	t.Helper()
	f := &managedMCPFixture{}
	var closers []func()
	onStop := func(fn func()) { closers = append(closers, fn) }
	f.stop = sync.OnceFunc(func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	})
	t.Cleanup(f.stop)
	var err error
	f.system, err = storage.New(filepath.Join(options.dir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	onStop(func() { _ = f.system.Close() })
	stores, err := storage.NewUserStores(f.system, storage.UserStoreOptions{MaxOpen: 2})
	if err != nil {
		t.Fatal(err)
	}
	onStop(func() {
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
	imap, err := mail.NewUserIMAP(ctx, f.accounts, store.NewBlobStore(filepath.Join(options.dir, "blobs")), syncer.Events())
	if err != nil {
		t.Fatal(err)
	}
	f.imap = imap
	// New installs its database's DAV server check for the whole package;
	// put the previous one back so later tests don't use a closed database.
	previousPolicy := davServerPolicy.Load()
	t.Cleanup(func() { davServerPolicy.Store(previousPolicy) })
	f.h = New(f.system, nil, syncer, imap.Blobs(), manager, "")
	userStorage := UserStorageOptions{Accounts: f.accounts, IMAP: imap, MCPIssuer: issuer}
	if options.instanceSecret != "" {
		userStorage.Credentials, err = mailauth.NewUserCredentials(ctx, &mailauth.Config{}, routing, testMailboxCredentialKey)
		if err != nil {
			t.Fatal(err)
		}
	}
	onStop(func() {
		cancel()
		imap.Wait()
		if userStorage.Credentials != nil {
			userStorage.Credentials.Wait()
		}
		f.h.WaitUserContactBackfills()
		f.h.WaitUserDeletions()
		f.h.WaitAvatarWorkers()
	})
	mux := http.NewServeMux()
	if err := f.h.RegisterUserStorageRoutes(ctx, mux, routing, userStorage); err != nil {
		t.Fatal(err)
	}
	if options.instanceSecret != "" {
		if err := f.h.RegisterInstanceRoutes(mux, options.instanceSecret); err != nil {
			t.Fatal(err)
		}
	}
	f.h.SetMCPDispatch(mux)
	f.mux = mux
	f.server = httptest.NewServer(manager.Middleware(mux))
	onStop(f.server.Close)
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
	return f.connect(t, f.issuer.Token(t, subject, "http://aura-gofer:8090/mcp"))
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

// ensureUser makes userID a Gofer user as the issuer's first token would,
// for a test that reaches the user's store before any MCP call.
func (f *managedMCPFixture) ensureUser(t *testing.T, userID string) {
	t.Helper()
	if _, err := f.h.auth.EnsureExternalUser(t.Context(), managedMCPIssuer, userID); err != nil {
		t.Fatal(err)
	}
}

// token makes a Gofer token for userID with every scope.
func (f *managedMCPFixture) token(t *testing.T, userID string) string {
	t.Helper()
	f.ensureUser(t, userID)
	_, secret, err := f.system.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: userID, Name: "Assistant", Scopes: MCPScopes})
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// asUser runs handler as userID, signed in, and returns its answer.
func (f *managedMCPFixture) asUser(userID string, handler http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler(rec, req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: userID})))
	return rec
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

// A bearer that is neither the issuer's nor Gofer's is refused, and no user
// is created; so is a Gofer token while no policy gives its user AI access.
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
	if _, err := f.verify(t, f.issuer.Token(t, managedMCPAlex, "http://aura-gofer:8090/mcp")); err != nil {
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

// AI access is off in managed mode until a policy turns it on: a token is
// refused, Settings says why and makes none, and the consent page lets no
// app in. Turned on for everyone, the same token works.
func TestManagedMCPIsOffUntilAPolicyAllowsIt(t *testing.T) {
	f := newManagedMCPServer(t, nil)
	secret := f.token(t, managedMCPAlex)
	if status := f.postMCP(t, secret); status != http.StatusUnauthorized {
		t.Fatalf("token with AI access off: status %d, want 401", status)
	}
	routed := f.h.ownedMailbox
	panel := f.asUser(managedMCPAlex, routed.handleMCPSettingsPanel, httptest.NewRequest(http.MethodGet, "/api/settings/mcp", nil))
	if panel.Code != http.StatusOK || !strings.Contains(panel.Body.String(), "Your administrator doesn&#39;t allow AI access.") || strings.Contains(panel.Body.String(), "mcp-endpoint") {
		t.Fatalf("Settings with AI access off: %d %s", panel.Code, panel.Body.String())
	}
	create := httptest.NewRequest(http.MethodPost, mcpTokensPath, strings.NewReader("name=Assistant&scope=mail.read"))
	create.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := f.asUser(managedMCPAlex, routed.handleCreateMCPToken, create); rec.Code != http.StatusForbidden {
		t.Fatalf("make a token with AI access off: %d %s", rec.Code, rec.Body.String())
	}
	client, err := f.system.RegisterOAuthClient(t.Context(), "Notes app", []string{"https://notes.example/callback"})
	if err != nil {
		t.Fatal(err)
	}
	consent := httptest.NewRequest(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+client.ID+"&redirect_uri=https%3A%2F%2Fnotes.example%2Fcallback&code_challenge=abc&code_challenge_method=S256&state=s", nil)
	if rec := f.asUser(managedMCPAlex, routed.handleOAuthAuthorize, consent); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "so no app can be connected to your mail") {
		t.Fatalf("consent page with AI access off: %d %s", rec.Code, rec.Body.String())
	}

	setTestPolicyValue(t, f.system, policy.AIAccess, `true`)
	if status := f.postMCP(t, secret); status != http.StatusOK {
		t.Fatalf("token with AI access on: status %d, want 200", status)
	}
	panel = f.asUser(managedMCPAlex, routed.handleMCPSettingsPanel, httptest.NewRequest(http.MethodGet, "/api/settings/mcp", nil))
	if panel.Code != http.StatusOK || !strings.Contains(panel.Body.String(), "http://aura-gofer:8090/mcp") {
		t.Fatalf("Settings with AI access on: %d %s", panel.Code, panel.Body.String())
	}
}

// The resource metadata a 401 points to names the trusted issuer after
// Gofer's own sign-in, with the scope the issuer's tokens hold.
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
	if meta.Resource != "http://aura-gofer:8090/mcp" || !slices.Equal(meta.AuthorizationServers, []string{"http://aura-gofer:8090", managedMCPIssuer}) ||
		!slices.Equal(meta.ScopesSupported, append(slices.Clip(MCPScopes), mcpExternalScope)) {
		t.Fatalf("metadata = %+v", meta)
	}
}

// add_account runs the managed route: the mailbox is saved in the token's
// user's own store, never in the central database, and only that user
// sees it.
func TestManagedMCPAddAccountLandsInTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	added, result := mcpCall[mcpAddAccountOut](t, alex, "add_account", map[string]any{
		"email": "alex@example.com", "name": "Alex", "password": "synthetic",
		"imap_host": "imap.example.com", "smtp_host": "smtp.example.com", "skip_test": true,
	})
	if result.IsError || added.Account.ID == "" || added.Account.Email != "alex@example.com" {
		t.Fatalf("add_account = %+v (%s)", added, mcpResultText(result))
	}
	listed, result := mcpCall[mcpListAccountsOut](t, alex, "list_accounts", nil)
	if result.IsError || len(listed.Accounts) != 1 || listed.Accounts[0].ID != added.Account.ID {
		t.Fatalf("Alex's accounts = %+v (%s)", listed, mcpResultText(result))
	}
	listed, result = mcpCall[mcpListAccountsOut](t, f.session(t, managedMCPSam), "list_accounts", nil)
	if result.IsError || len(listed.Accounts) != 0 {
		t.Fatalf("Sam's accounts = %+v (%s)", listed, mcpResultText(result))
	}
	var stored []models.Account
	if err := f.h.ownedMailbox.withUserDB(t.Context(), managedMCPAlex, func(db *storage.DB) error {
		var err error
		stored, err = db.GetAccounts(t.Context(), managedMCPAlex)
		return err
	}); err != nil || len(stored) != 1 || stored[0].ID != added.Account.ID {
		t.Fatalf("Alex's store holds %+v, %v", stored, err)
	}
	var central int
	if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&central); err != nil || central != 0 {
		t.Fatalf("the central database holds %d accounts, %v", central, err)
	}
}

// Two users' tool calls at once each run as their own user: each mailbox
// lands in its owner's store, and neither sees the other's.
func TestManagedMCPConcurrentCallsKeepTheirUsers(t *testing.T) {
	f := newManagedMCPFixture(t)
	users := map[string]string{managedMCPAlex: "alex@example.com", managedMCPSam: "sam@example.com"}
	sessions := map[string]*mcp.ClientSession{}
	for subject := range users {
		sessions[subject] = f.session(t, subject)
	}
	var wg sync.WaitGroup
	for subject, email := range users {
		wg.Go(func() {
			result, err := sessions[subject].CallTool(t.Context(), &mcp.CallToolParams{Name: "add_account", Arguments: map[string]any{
				"email": email, "password": "synthetic", "imap_host": "imap.example.com", "smtp_host": "smtp.example.com", "skip_test": true,
			}})
			if err != nil {
				t.Errorf("add_account for %s: %v", email, err)
			} else if result.IsError {
				t.Errorf("add_account for %s: %s", email, mcpResultText(result))
			}
		})
	}
	wg.Wait()
	for subject, email := range users {
		out, result := mcpCall[mcpListAccountsOut](t, sessions[subject], "list_accounts", nil)
		if result.IsError || len(out.Accounts) != 1 || out.Accounts[0].Email != email {
			t.Errorf("%s's accounts = %+v (%s)", email, out, mcpResultText(result))
		}
	}
}

// The From address Gofer made for a shared mailbox turns off in the
// user's own store, through the same managed route as the web app's
// identities panel.
func TestManagedMCPTurnsOffASharedMailboxIdentity(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	if _, result := mcpCall[mcpListAccountsOut](t, alex, "list_accounts", nil); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	ctx := t.Context()
	account, err := f.accounts.CreateAccount(ctx, managedMCPAlex, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: "alex", Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	inAlexsStore := func(fn func(*storage.DB) error) {
		t.Helper()
		if err := f.h.ownedMailbox.withUserDB(ctx, managedMCPAlex, fn); err != nil {
			t.Fatal(err)
		}
	}
	var identityID string
	inAlexsStore(func(db *storage.DB) error {
		if err := db.MergeUISettings(ctx, managedMCPAlex, map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
			return err
		}
		if _, _, err := db.ApplySharedMailboxDiscovery(ctx, account.ID, []string{"support@example.com"}, true, time.Now()); err != nil {
			return err
		}
		identities, err := db.ListSharedMailboxIdentities(ctx, account.ID)
		if err == nil && len(identities) == 1 {
			identityID = identities[0].IdentityID
		}
		return err
	})
	if identityID == "" {
		t.Fatal("no identity was made for the shared mailbox")
	}
	out, result := mcpCall[mcpIdentitiesOut](t, alex, "set_shared_identity_enabled", map[string]any{"account_id": account.ID, "identity_id": identityID, "enabled": false})
	if result.IsError {
		t.Fatalf("set_shared_identity_enabled: %s", mcpResultText(result))
	}
	state := ""
	for _, identity := range out.Identities {
		if identity.ID == identityID {
			state = identity.State
		}
	}
	inAlexsStore(func(db *storage.DB) error {
		identities, err := db.ListSharedMailboxIdentities(ctx, account.ID)
		if err == nil && (len(identities) != 1 || identities[0].State != storage.SharedIdentityDisabled || state != storage.SharedIdentityDisabled) {
			t.Errorf("after turning it off: stored %+v, tool said %q", identities, state)
		}
		return err
	})
}

// managedMCPAddAccount adds a mailbox for the session's user through
// add_account, with args added to the call, and returns the tool's answer.
// The hosts are under .invalid, so nothing a test reaches can answer.
func managedMCPAddAccount(t *testing.T, session *mcp.ClientSession, args map[string]any) mcpAddAccountOut {
	t.Helper()
	call := map[string]any{"email": "alex@example.invalid", "name": "Alex", "password": "synthetic",
		"imap_host": "imap.example.invalid", "smtp_host": "smtp.example.invalid", "skip_test": true}
	for key, value := range args {
		call[key] = value
	}
	added, result := mcpCall[mcpAddAccountOut](t, session, "add_account", call)
	if result.IsError || added.Account.ID == "" {
		t.Fatalf("add_account = %+v (%s)", added, mcpResultText(result))
	}
	return added
}

// add_account with calendar on reads the new account's settings from the
// user's own store once the calendars are looked for; none are found, and
// the account is still added.
func TestManagedMCPAddAccountWithCalendarReadsTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	added := managedMCPAddAccount(t, f.session(t, managedMCPAlex), map[string]any{"calendar": true})
	if len(added.Notes) != 1 || !strings.HasPrefix(added.Notes[0], "calendar: ") {
		t.Fatalf("notes = %q", added.Notes)
	}
}

// update_account starts from the account's settings in the user's own store.
func TestManagedMCPUpdateAccountReadsTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	added := managedMCPAddAccount(t, alex, nil)
	out, result := mcpCall[mcpAccount](t, alex, "update_account", map[string]any{"account_id": added.Account.ID, "name": "Alex at work"})
	if result.IsError || out.Name != "Alex at work" {
		t.Fatalf("update_account = %+v (%s)", out, mcpResultText(result))
	}
}

// A tool that changes one account refuses an empty account_id, which would
// otherwise read as every account: with none it would fail, and with one it
// would change that one unasked.
func TestManagedMCPAccountToolsRefuseAnEmptyAccountID(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	calls := map[string]map[string]any{
		"set_account_services":        {"account_id": "", "mail": false},
		"update_account":              {"account_id": "", "name": "Someone else"},
		"set_account_color":           {"account_id": "", "color": "#ef4444"},
		"set_shared_mailbox_enabled":  {"account_id": "", "email": "team@example.com", "enabled": true},
		"rename_shared_mailbox":       {"account_id": "", "email": "team@example.com", "name": "Team"},
		"remove_account":              {"account_id": "", "account": "alex@example.org", "confirm": true},
		"create_folder":               {"account_id": "", "name": "Receipts"},
		"reorder_folders":             {"account_id": "", "folder_ids": []string{"1"}},
		"set_folder_roles":            {"account_id": "", "roles": map[string]string{"archive": "1"}},
		"set_account_signatures":      {"account_id": ""},
		"save_identity":               {"account_id": "", "email": "desk@example.org"},
		"delete_identity":             {"account_id": "", "identity_id": "x", "email": "desk@example.org", "account": "alex@example.org"},
		"set_default_identity":        {"account_id": "", "identity_id": ""},
		"set_shared_identity_enabled": {"account_id": "", "identity_id": "x", "enabled": false},
	}
	check := func(when string) {
		t.Helper()
		for tool, args := range calls {
			if _, result := mcpCall[map[string]any](t, alex, tool, args); !result.IsError || !strings.Contains(mcpResultText(result), "account_id is required") {
				t.Errorf("%s %s: %v %s", tool, when, result.IsError, mcpResultText(result))
			}
		}
	}
	check("with no account")
	added := managedMCPAddAccount(t, alex, nil)
	check("with one account")
	out, result := mcpCall[mcpAccount](t, alex, "update_account", map[string]any{"account_id": added.Account.ID})
	if result.IsError || out.Name != "Alex" || out.Color != added.Account.Color || !out.MailSync {
		t.Fatalf("the account is now %+v (%s)", out, mcpResultText(result))
	}
}

// Turning contacts or calendars on reads the account's settings from the
// user's own store before looking for them; the servers given do not
// exist, so the tool says which service failed.
func TestManagedMCPSetAccountServicesReadsTheUsersStore(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	added := managedMCPAddAccount(t, alex, nil)
	for _, service := range [][2]string{{"contacts", "carddav_url"}, {"calendar", "caldav_url"}} {
		t.Run(service[0], func(t *testing.T) {
			_, result := mcpCall[mcpAccount](t, alex, "set_account_services", map[string]any{"account_id": added.Account.ID, service[0]: true, service[1]: "https://dav.example.invalid/"})
			if !result.IsError || !strings.HasPrefix(mcpResultText(result), service[0]+": ") {
				t.Errorf("%s on: %s", service[0], mcpResultText(result))
			}
		})
	}
}
