package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/handler/mcptest"
)

// A managed Gofer's host removes a person it no longer serves: the instance
// route deletes the Gofer user its edge issuer knows by subject, with every
// mailbox, store and credential, and keeps the subject out from then on.

const instanceUsersSecret = "instance-secret-for-tests"

func newInstanceUsersFixture(t *testing.T, dir string) *managedMCPFixture {
	t.Helper()
	issuer := mcptest.NewIssuer(t, managedMCPIssuer)
	f := openManagedServer(t, &MCPExternalIssuer{Issuer: managedMCPIssuer, JWKSURL: issuer.JWKSURL, Audiences: managedMCPAudiences},
		managedServerOptions{dir: dir, instanceSecret: instanceUsersSecret})
	f.issuer = issuer
	return f
}

type instanceAnswer struct {
	AccountID string `json:"account_id"`
	Status    string `json:"status"`
	Error     string `json:"error"`
}

// instance sends a request to an instance route through the server, so the
// sign-in middleware decides whether it is one.
func (f *managedMCPFixture) instance(t *testing.T, method, path, secret, body string) (int, instanceAnswer) {
	t.Helper()
	request, err := http.NewRequest(method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if secret != "" {
		request.Header.Set("X-Gofer-Admin-Secret", secret)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var answer instanceAnswer
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil && response.StatusCode != http.StatusNotFound {
		t.Fatalf("%s %s answered %d without JSON: %v", method, path, response.StatusCode, err)
	}
	return response.StatusCode, answer
}

func (f *managedMCPFixture) deleteUser(t *testing.T, subject string) (int, instanceAnswer) {
	t.Helper()
	return f.instance(t, http.MethodDelete, "/instance/users/"+subject, instanceUsersSecret, "")
}

func (f *managedMCPFixture) importIMAP(t *testing.T, subject, source string) (int, instanceAnswer) {
	t.Helper()
	body := fmt.Sprintf(`{"source_id":%q,"provider":"imap","email":"sam@example.net","display_name":"Sam","imap":{"imap_host":"127.0.0.1","imap_port":1,"imap_tls":"tls","smtp_host":"127.0.0.1","smtp_port":1,"smtp_tls":"tls","username":"sam@example.net","password":"imap-password-sentinel"}}`, source)
	return f.instance(t, http.MethodPost, "/instance/users/"+subject+"/imports", instanceUsersSecret, body)
}

// importedAccount imports one IMAP account for subject and returns its id.
func (f *managedMCPFixture) importedAccount(t *testing.T, subject, source string) string {
	t.Helper()
	code, answer := f.importIMAP(t, subject, source)
	if code != http.StatusCreated || answer.AccountID == "" {
		t.Fatalf("import for %s = %d %+v", subject, code, answer)
	}
	return answer.AccountID
}

func (f *managedMCPFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.system.Read().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *managedMCPFixture) storeState(t *testing.T, subject string) string {
	t.Helper()
	var state string
	if err := f.system.Read().QueryRow(`SELECT state FROM gofer_user_store_directory WHERE user_id=?`, subject).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// waitUserGone waits for the removal worker to delete subject's user.
func (f *managedMCPFixture) waitUserGone(t *testing.T, subject string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for f.count(t, `SELECT COUNT(*) FROM users WHERE id=?`, subject) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("user %s is still there", subject)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// userStoreFile is where the per-user stores keep subject's database.
func userStoreFile(dir, subject string) string {
	hash := sha256.Sum256([]byte(subject))
	return filepath.Join(dir, "system.db.users", hex.EncodeToString(hash[:])+".db")
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestInstanceDeleteUserRemovesEverything(t *testing.T) {
	dir := t.TempDir()
	f := newInstanceUsersFixture(t, dir)
	account := f.importedAccount(t, managedMCPAlex, "pim-alex-1")
	// An IMAP account has no grant; a sealed one stands in for an OAuth account's.
	if _, err := f.system.Write().Exec(`INSERT INTO gofer_mailbox_credentials(id,account_id,user_id,provider,provider_account_id,access_token_ciphertext,key_version) VALUES('seeded',?,?,'google','seeded-subject',x'01',2)`,
		account, managedMCPAlex); err != nil {
		t.Fatal(err)
	}
	if !fileExists(t, userStoreFile(dir, managedMCPAlex)) {
		t.Fatal("the person's store file is not where the test looks")
	}

	code, answer := f.deleteUser(t, managedMCPAlex)
	if code != http.StatusAccepted || answer.Status != "deleting" {
		t.Fatalf("DELETE = %d %+v", code, answer)
	}
	f.waitUserGone(t, managedMCPAlex)

	if n := f.count(t, `SELECT COUNT(*) FROM auth_identities WHERE subject=?`, managedMCPAlex); n != 0 {
		t.Fatalf("%d sign-in identities left", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM gofer_mailbox_credentials WHERE account_id=?`, account); n != 0 {
		t.Fatalf("%d mailbox credentials left", n)
	}
	if state := f.storeState(t, managedMCPAlex); state != "removed" {
		t.Fatalf("store state %q", state)
	}
	if fileExists(t, userStoreFile(dir, managedMCPAlex)) {
		t.Fatal("the person's store file is still there")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM instance_imports WHERE subject=?`, managedMCPAlex); n != 1 {
		t.Fatalf("%d import ledger rows, want the one kept", n)
	}
}

func TestInstanceDeleteUserSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	f := newInstanceUsersFixture(t, dir)
	f.importedAccount(t, managedMCPAlex, "pim-alex-1")
	// The process stops after the route made its intent durable and before
	// the removal worker took the job.
	f.h.WaitUserDeletions()
	routed := f.h.ownedMailbox
	if err := routed.userCredentials.MarkSubjectRemoved(t.Context(), managedMCPAlex); err != nil {
		t.Fatal(err)
	}
	if _, err := routed.auth.PrepareInstanceUserDeletion(t.Context(), managedMCPIssuer, managedMCPAlex); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM users WHERE id=? AND deletion_pending=1`, managedMCPAlex); n != 1 {
		t.Fatal("the intent is not durable before the restart")
	}
	f.stop()

	g := newInstanceUsersFixture(t, dir)
	g.waitUserGone(t, managedMCPAlex)
	if state := g.storeState(t, managedMCPAlex); state != "removed" {
		t.Fatalf("store state %q", state)
	}
	if code, answer := g.deleteUser(t, managedMCPAlex); code != http.StatusOK || answer.Status != "absent" {
		t.Fatalf("DELETE after the restart = %d %+v", code, answer)
	}
}

func TestInstanceDeleteUserIsIdempotent(t *testing.T) {
	f := newInstanceUsersFixture(t, t.TempDir())
	if code, answer := f.deleteUser(t, managedMCPSam); code != http.StatusOK || answer.Status != "absent" {
		t.Fatalf("DELETE of an unknown subject = %d %+v", code, answer)
	}
	account := f.importedAccount(t, managedMCPAlex, "pim-alex-1")

	// Work on the account holds the removal at its drain, so both requests
	// land while the person is pending.
	held, release := make(chan struct{}), make(chan struct{})
	working := make(chan error, 1)
	go func() {
		working <- f.h.ownedMailbox.userStorage.WithAccountActivityForUser(t.Context(), managedMCPAlex, account, func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	var wg sync.WaitGroup
	codes := make([]int, 2)
	answers := make([]instanceAnswer, 2)
	for i := range codes {
		wg.Go(func() { codes[i], answers[i] = f.deleteUser(t, managedMCPAlex) })
	}
	wg.Wait()
	for i := range codes {
		if codes[i] != http.StatusAccepted || answers[i].Status != "deleting" {
			t.Fatalf("racing DELETE %d = %d %+v", i, codes[i], answers[i])
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM auth_events WHERE event_type='user_deletion_started' AND subject_user_id=?`, managedMCPAlex); n != 1 {
		t.Fatalf("%d deletion start events", n)
	}
	close(release)
	if err := <-working; err != nil {
		t.Fatal(err)
	}
	f.waitUserGone(t, managedMCPAlex)
	if code, answer := f.deleteUser(t, managedMCPAlex); code != http.StatusOK || answer.Status != "absent" {
		t.Fatalf("DELETE after completion = %d %+v", code, answer)
	}
}

func TestInstanceDeleteUserGuards(t *testing.T) {
	f := newInstanceUsersFixture(t, t.TempDir())
	f.importedAccount(t, managedMCPAlex, "pim-alex-1")
	// The schema keeps administrators from being an issuer's subject, so
	// the protected person a subject can reach is the one who set Gofer up.
	f.importedAccount(t, managedMCPSam, "pim-sam-1")
	if _, err := f.system.Write().Exec(`INSERT INTO auth_system_state (id, initialized, owner_user_id, initialized_at) VALUES (1, 1, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO UPDATE SET owner_user_id=excluded.owner_user_id`, managedMCPSam); err != nil {
		t.Fatal(err)
	}

	// With no secret the routes are not there at all.
	off := http.NewServeMux()
	if err := f.h.RegisterInstanceRoutes(off, ""); err != nil {
		t.Fatal(err)
	}
	unsecured := httptest.NewRequest(http.MethodDelete, "/instance/users/"+managedMCPAlex, nil)
	unsecured.Header.Set("X-Gofer-Admin-Secret", instanceUsersSecret)
	response := httptest.NewRecorder()
	off.ServeHTTP(response, unsecured)
	if response.Code != http.StatusNotFound {
		t.Fatalf("DELETE with no secret configured = %d", response.Code)
	}

	for _, probe := range []struct {
		name, subject, secret string
		code                  int
		error                 string
	}{
		{"wrong secret", managedMCPAlex, "wrong", http.StatusUnauthorized, "unauthorized"},
		{"no secret sent", managedMCPAlex, "", http.StatusUnauthorized, "unauthorized"},
		{"not a UUID", "alex", instanceUsersSecret, http.StatusBadRequest, "invalid-subject"},
		{"upper-case UUID", strings.ToUpper(managedMCPAlex), instanceUsersSecret, http.StatusBadRequest, "invalid-subject"},
		{"over-long", strings.Repeat("a", 300), instanceUsersSecret, http.StatusBadRequest, "invalid-subject"},
		{"setup owner", managedMCPSam, instanceUsersSecret, http.StatusConflict, "not-deletable"},
	} {
		code, answer := f.instance(t, http.MethodDelete, "/instance/users/"+probe.subject, probe.secret, "")
		if code != probe.code || answer.Error != probe.error {
			t.Errorf("%s: DELETE = %d %+v, want %d %q", probe.name, code, answer, probe.code, probe.error)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM users WHERE status='active' AND deletion_pending=0 AND id IN (?,?)`, managedMCPAlex, managedMCPSam); n != 2 {
		t.Fatalf("a refused DELETE changed a user: %d of 2 untouched", n)
	}
}

func TestInstanceDeleteUserLeavesOthers(t *testing.T) {
	dir := t.TempDir()
	f := newInstanceUsersFixture(t, dir)
	f.importedAccount(t, managedMCPAlex, "pim-alex-1")
	samAccount := f.importedAccount(t, managedMCPSam, "pim-sam-1")

	if code, answer := f.deleteUser(t, managedMCPAlex); code != http.StatusAccepted {
		t.Fatalf("DELETE = %d %+v", code, answer)
	}
	f.waitUserGone(t, managedMCPAlex)

	if n := f.count(t, `SELECT COUNT(*) FROM users WHERE id=? AND status='active' AND deletion_pending=0`, managedMCPSam); n != 1 {
		t.Fatal("the other person's user changed")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM gofer_account_directory WHERE user_id=? AND account_id=? AND state='active'`, managedMCPSam, samAccount); n != 1 {
		t.Fatal("the other person's account changed")
	}
	if state := f.storeState(t, managedMCPSam); state != "present" || !fileExists(t, userStoreFile(dir, managedMCPSam)) {
		t.Fatalf("the other person's store is %q", state)
	}
	if code, answer := f.importIMAP(t, managedMCPSam, "pim-sam-2"); code != http.StatusCreated || answer.AccountID != samAccount {
		t.Fatalf("the other person's next import = %d %+v", code, answer)
	}
}

func TestImportRefusesRemovedSubject(t *testing.T) {
	f := newInstanceUsersFixture(t, t.TempDir())
	f.importedAccount(t, managedMCPAlex, "pim-alex-1")
	if code, answer := f.deleteUser(t, managedMCPAlex); code != http.StatusAccepted {
		t.Fatalf("DELETE = %d %+v", code, answer)
	}
	f.waitUserGone(t, managedMCPAlex)

	if code, answer := f.importIMAP(t, managedMCPAlex, "pim-alex-2"); code != http.StatusGone || answer.Error != "subject-removed" {
		t.Fatalf("import of a new account = %d %+v", code, answer)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM users WHERE id=?`, managedMCPAlex); n != 0 {
		t.Fatal("the refused import made a user")
	}
	if code, answer := f.importIMAP(t, managedMCPAlex, "pim-alex-1"); code != http.StatusOK || answer.Status != "already-imported" {
		t.Fatalf("import of the old account = %d %+v", code, answer)
	}
}

// A token the issuer made before it removed the person, still unexpired,
// does not make the deleted user again, nor does a later one.
func TestRemovedSubjectsTokenMakesNoUser(t *testing.T) {
	f := newInstanceUsersFixture(t, t.TempDir())
	token := f.issuer.Token(t, managedMCPAlex, "http://aura-gofer:8090/mcp")
	if code := f.postMCP(t, token); code != http.StatusOK {
		t.Fatalf("MCP before the removal = %d", code)
	}
	if code, answer := f.deleteUser(t, managedMCPAlex); code != http.StatusAccepted {
		t.Fatalf("DELETE = %d %+v", code, answer)
	}
	f.waitUserGone(t, managedMCPAlex)

	for _, bearer := range []string{token, f.issuer.Token(t, managedMCPAlex, "http://aura-gofer:8090/mcp")} {
		if code := f.postMCP(t, bearer); code != http.StatusUnauthorized {
			t.Fatalf("MCP after the removal = %d, want 401", code)
		}
	}
	if n := f.count(t, `SELECT (SELECT COUNT(*) FROM users WHERE id=?) + (SELECT COUNT(*) FROM auth_identities WHERE subject=?)`, managedMCPAlex, managedMCPAlex); n != 0 {
		t.Fatalf("the removed person came back: %d rows", n)
	}
	if code := f.postMCP(t, f.issuer.Token(t, managedMCPSam, "http://aura-gofer:8090/mcp")); code != http.StatusOK {
		t.Fatalf("another person's first token = %d", code)
	}
}
