package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpInsideRefused checks that a call for something with things inside is
// refused in words that hold every one of want, and that it changed nothing.
func mcpInsideRefused(t *testing.T, db *storage.DB, call func(string, map[string]any) (map[string]any, bool, string), tool string, args map[string]any, want ...string) {
	t.Helper()
	before := mcpNamedState(t, db)
	_, isErr, text := call(tool, args)
	if !isErr || len(text) > 2048 {
		t.Errorf("%s %v: %v, %d bytes: %s", tool, args, isErr, len(text), text)
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s %v: lacks %q: %s", tool, args, w, text)
		}
	}
	if after := mcpNamedState(t, db); after != before {
		t.Fatalf("%s %v: something changed:\n%s\nwas:\n%s", tool, args, after, before)
	}
}

func mcpAddLabels(t *testing.T, db *storage.DB, names ...string) {
	t.Helper()
	for i, name := range names {
		if err := db.UpsertLabels(t.Context(), []storage.LabelInput{{AccountID: "google", Name: name, ProviderID: fmt.Sprintf("Inside_%s_%d", name, i), ProviderType: storage.LabelProviderGmail}}); err != nil {
			t.Fatal(err)
		}
	}
}

// Deleting a label takes the labels nested in it, so the call names them all.
func TestMCPDeleteTagNamesTheLabelsInside(t *testing.T) {
	db, o, call := mcpNamedSession(t, nil, MCPScopeMailRead, MCPScopeSettings)
	mcpAddLabels(t, db, "Clienti", "Clienti/Rossi", "Clienti/Bianchi")
	var tagID string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT id FROM labels WHERE name = 'Clienti'`).Scan(&tagID); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"tag_id": tagID, "name": "Clienti", "account": "me@gmail.example", "confirm": true}
	real := []string{`"Clienti/Bianchi"`, `"Clienti/Rossi"`, "2"}
	mcpInsideRefused(t, db, call, "delete_tag", args, real...)
	for _, nested := range [][]string{
		{}, {"Clienti/Rossi"}, {"Clienti/Rossi", "Clienti/Verdi"}, {"Clienti/Rossi", "Clienti/Bianchi", "Clienti/Verdi"},
		{"Clienti/Rossi", "Clienti/Rossi"}, {"Clienti/Rossi", "Clienti/Bianchi", "Clienti/Rossi"}, {"Rossi", "Bianchi"}, {"clienti/rossi", "Clienti/Bianchi"},
	} {
		mcpInsideRefused(t, db, call, "delete_tag", mcpWith(args, "nested", nested), real...)
	}

	// One made since the client read the names is named too.
	mcpAddLabels(t, db, "Clienti/Neri")
	mcpInsideRefused(t, db, call, "delete_tag", mcpWith(args, "nested", []string{"Clienti/Rossi", "Clienti/Bianchi"}), `"Clienti/Neri"`, "3")

	if _, isErr, text := call("delete_tag", mcpWith(args, "nested", []string{" Clienti/Rossi", "Clienti/Neri", "Clienti/Bianchi"})); isErr {
		t.Fatalf("every label named: %s", text)
	}
	var left int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM labels WHERE name LIKE 'Clienti%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d labels left, %v", left, err)
	}

	// With nothing inside, naming something is wrong.
	mcpInsideRefused(t, db, call, "delete_tag", map[string]any{"tag_id": o.tagID, "name": "Invoices 2025", "account": "me@gmail.example", "confirm": true, "nested": []string{"Invoices 2025/Old"}}, "nested")
}

// A long list is cut to what Aura shows of an error, and says how many there
// are.
func TestMCPDeleteTagCutsALongListOfLabels(t *testing.T) {
	db, _, call := mcpNamedSession(t, nil, MCPScopeSettings)
	names := []string{"Long"}
	for i := range 80 {
		names = append(names, fmt.Sprintf("Long/A label with a rather long name, number %02d", i))
	}
	mcpAddLabels(t, db, names...)
	var tagID string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT id FROM labels WHERE name = 'Long'`).Scan(&tagID); err != nil {
		t.Fatal(err)
	}
	mcpInsideRefused(t, db, call, "delete_tag", map[string]any{"tag_id": tagID, "name": "Long", "account": "me@gmail.example", "confirm": true},
		"80", `"Long/A label with a rather long name, number 00"`, "list_tags")
}

// A Local folder deleted for good takes its subfolders and their mail, so the
// call names them; to Trash it takes them too, and says which.
func TestMCPDeleteFolderNamesItsSubfolders(t *testing.T) {
	db, _, call := mcpNamedSession(t, nil, MCPScopeMailRead, MCPScopeSettings)
	// One list_folders leaves out still goes with its parent.
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: "local-closed", AccountID: "local", RemoteID: "Receipts/Closed", ParentID: "local-receipts", Name: "Closed", Role: "custom"}}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"folder_id": "local-receipts", "folder": "Receipts", "account": "Local folders", "permanent": true, "confirm": true}
	real := []string{`"Receipts/Closed"`, `"Receipts/Old"`, "2"}
	mcpInsideRefused(t, db, call, "delete_folder", args, real...)
	for _, subfolders := range [][]string{{"Receipts/Old"}, {"Old", "Closed"}, {"Receipts/Old", "Receipts/Old"}} {
		mcpInsideRefused(t, db, call, "delete_folder", mcpWith(args, "subfolders", subfolders), real...)
	}
	// Given for a move to Trash, the list is checked all the same.
	toTrash := mcpWith(args, "permanent", false)
	mcpInsideRefused(t, db, call, "delete_folder", mcpWith(toTrash, "subfolders", []string{"Receipts/Old"}), real...)

	mcpInsideRefused(t, db, call, "delete_folder", map[string]any{"folder_id": "local-old", "folder": "Receipts/Old", "account": "Local folders", "permanent": true, "confirm": true, "subfolders": []string{"Receipts/Old/Older"}}, "subfolders")

	out, isErr, text := call("delete_folder", toTrash)
	if isErr || !strings.Contains(fmt.Sprint(out), "Receipts/Old") {
		t.Fatalf("to Trash without the list: %v %s", isErr, text)
	}
	// In Trash now, from where it goes for good.
	args["folder"] = "Trash/Receipts"
	mcpInsideRefused(t, db, call, "delete_folder", args, `"Trash/Receipts/Old"`)
	if _, isErr, text := call("delete_folder", mcpWith(args, "subfolders", []string{"Trash/Receipts/Closed", "Trash/Receipts/Old"})); isErr {
		t.Fatalf("every subfolder named: %s", text)
	}
	var left int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM folders WHERE id IN ('local-receipts', 'local-old', 'local-closed') AND discovery_state = 'active'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d folders left, %v", left, err)
	}
}

// The same over IMAP, where the server loses the mailboxes.
func TestMCPDeleteFolderNamesItsSubfoldersOnTheMailServer(t *testing.T) {
	f := newMailExportFixture(t)
	ctx := t.Context()
	for _, folder := range []struct{ id, parent, remote, name string }{{"projects", "", "Projects", "Projects"}, {"projects-2025", "projects", "Projects/2025", "2025"}} {
		f.createServerFolder(t, folder.remote)
		parent := ""
		if folder.parent != "" {
			parent = f.account.ID + "-" + folder.parent
		}
		if err := f.db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: f.account.ID + "-" + folder.id, AccountID: f.account.ID, ParentID: parent, RemoteID: folder.remote, Name: folder.name, Role: "custom", Selectable: true}}); err != nil {
			t.Fatal(err)
		}
	}
	f.h.syncer = mailpkg.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
	f.h.auth = auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, f.db)
	mux := http.NewServeMux()
	f.h.RegisterRoutes(mux)
	f.h.SetMCPDispatch(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, secret, err := f.db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeSettings}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, result := mcpCall[map[string]any](t, session, tool, args)
		return out, result.IsError, mcpResultText(result)
	}
	args := map[string]any{"folder_id": f.account.ID + "-projects", "folder": "Projects", "account": "robin@example.test", "permanent": true, "confirm": true}
	mcpInsideRefused(t, f.db, call, "delete_folder", args, `"Projects/2025"`)
	if !slices.Contains(f.serverFolders(t), "Projects/2025") {
		t.Fatalf("a refused call deleted on the server: %v", f.serverFolders(t))
	}
	if _, isErr, text := call("delete_folder", mcpWith(args, "subfolders", []string{"Projects/2025"})); isErr {
		t.Fatalf("every subfolder named: %s", text)
	}
	if left := f.serverFolders(t); slices.Contains(left, "Projects") || slices.Contains(left, "Projects/2025") {
		t.Fatalf("the server still has %v", left)
	}
}

// Emptying Spam moves its mail to Trash, and the tool says so.
func TestMCPEmptyFolderSaysWhatHappensToSpam(t *testing.T) {
	_, _, call := mcpNamedSession(t, nil, MCPScopeMailOrganize)
	_, isErr, text := call("empty_folder", map[string]any{"folder_id": "own-trash", "folder": "Trash", "account": "owner@example.com"})
	if !isErr || !strings.Contains(text, "Spam goes to Trash") {
		t.Fatalf("empty_folder without confirm: %v %s", isErr, text)
	}
}

// Outlook moves a folder outside Deleted Items there, permanent or not, and
// one inside it away for good: only that one needs its subfolders named.
func TestMCPDeleteFolderNamesSubfoldersOnlyWhenOutlookDeletesThem(t *testing.T) {
	h, db, _, call := mcpWriteSessionFor(t, nil, MCPScopeSettings)
	ctx := t.Context()
	mcpAddAccount(t, db, "hotmail", providers.ProviderOutlook, "me@hotmail.example", 5)
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider_account_id = 'ms-subject' WHERE id = 'hotmail'`); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "hotmail", providers.OAuthMicrosoft, "ms-subject", "token", "refresh", "Bearer", &expires, "https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite"); err != nil {
		t.Fatal(err)
	}
	h.mailboxAuth = manager
	graph := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	previous := outlookGraphBaseURL
	outlookGraphBaseURL = graph.URL
	t.Cleanup(func() { outlookGraphBaseURL = previous; graph.Close() })
	folder := func(id, parent, name, role string) storage.UpsertFolderInput {
		return storage.UpsertFolderInput{ID: id, AccountID: "hotmail", ParentID: parent, RemoteID: name, ProviderRemoteID: "graph-" + id, Name: name, Role: role, Selectable: true}
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		folder("ms-trash", "", "Trash", "trash"), folder("ms-work", "", "Work", "custom"), folder("ms-old", "ms-work", "Old", "custom"),
		folder("ms-gone", "ms-trash", "Gone", "custom"), folder("ms-deeper", "ms-gone", "Deeper", "custom"),
	}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"folder_id": "ms-gone", "folder": "Trash/Gone", "account": "me@hotmail.example", "permanent": true, "confirm": true}
	mcpInsideRefused(t, db, call, "delete_folder", args, `"Trash/Gone/Deeper"`)
	out, isErr, text := call("delete_folder", map[string]any{"folder_id": "ms-work", "folder": "Work", "account": "me@hotmail.example", "permanent": true, "confirm": true})
	if isErr || !strings.Contains(fmt.Sprint(out), "Work/Old") {
		t.Fatalf("a folder Outlook moves to Deleted Items: %v %s", isErr, text)
	}
}
