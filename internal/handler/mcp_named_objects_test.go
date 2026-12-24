package handler

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpNamedObjects are the IDs of what mcpNamedSession makes for the deletions
// that name their object.
type mcpNamedObjects struct {
	h                                                         *Handler
	draftID, noSubjectDraftID, tagID, identityID, signatureID string
}

// mcpNamedSession is mcpWriteSessionFor with Local folders holding a nested
// folder, two drafts, a Gmail label, a From address, a signature and a second
// account.
func mcpNamedSession(t *testing.T, mailboxes []string, scopes ...string) (*storage.DB, mcpNamedObjects, func(string, map[string]any) (map[string]any, bool, string)) {
	t.Helper()
	h, db, _, call := mcpWriteSessionFor(t, mailboxes, scopes...)
	ctx := t.Context()
	o := mcpNamedObjects{h: h}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(db.CreateLocalFoldersAccount(ctx, "owner", "local"))
	must(db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "local-receipts", AccountID: "local", RemoteID: "Receipts", Name: "Receipts", Role: "custom", Selectable: true},
		{ID: "local-old", AccountID: "local", RemoteID: "Receipts/Old", ParentID: "local-receipts", Name: "Old", Role: "custom", Selectable: true},
	}))
	mcpSaveSubject(t, db, "own-trash", "Old offer")
	mcpSaveSubject(t, db, "own-inbox", "Unread news")
	for _, d := range []struct {
		subject, internetID string
		id                  *string
	}{{"Plan for Monday", "<draft-monday@example.com>", &o.draftID}, {"", "<draft-blank@example.com>", &o.noSubjectDraftID}} {
		*d.id = d.internetID
		_, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-drafts",
			InternetMessageID: d.internetID, FromEmail: "owner@example.com", Subject: d.subject, Snippet: "See you."})
		must(err)
	}

	mcpAddAccount(t, db, "google", providers.ProviderGmail, "me@gmail.example", 5)
	_, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider_account_id = 'google-subject' WHERE id = 'google'`)
	must(err)
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	must(manager.UpsertOAuthAccount(ctx, "google", providers.OAuthGoogle, "google-subject", "gmail-token", "refresh-token", "Bearer", &expires, "https://mail.google.com/"))
	h.mailboxAuth = manager
	gmail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	previous := gmailAPIBaseURL
	gmailAPIBaseURL = gmail.URL
	t.Cleanup(func() { gmailAPIBaseURL = previous; gmail.Close() })
	must(db.UpsertLabels(ctx, []storage.LabelInput{{AccountID: "google", Name: "Invoices 2025", ProviderID: "Label_1", ProviderType: storage.LabelProviderGmail}}))
	must(db.Read().QueryRowContext(ctx, `SELECT id FROM labels WHERE name = 'Invoices 2025'`).Scan(&o.tagID))

	identity, err := db.SaveAccountIdentityGuarded(ctx, "owner", models.Identity{AccountID: "victim-account", Name: "Sales", Email: "sales@example.com"}, nil)
	must(err)
	signature, err := db.SaveSignature(ctx, "owner", models.Signature{Name: "Work signature", TextBody: "Ana"})
	must(err)
	o.identityID, o.signatureID = identity.ID, signature.ID
	mcpAddAccount(t, db, "family", "imap", "family@example.com", 6)
	return db, o, call
}

// mcpNamedState is everything the deletions may change.
func mcpNamedState(t *testing.T, db *storage.DB) string {
	t.Helper()
	var out strings.Builder
	for _, query := range []string{
		`SELECT id || ' ' || name || ' ' || COALESCE(parent_id, '') FROM folders ORDER BY 1`,
		`SELECT message_id || ' ' || folder_id || ' ' || is_deleted || ' ' || is_read FROM message_folder_state ORDER BY 1`,
		`SELECT id || ' ' || name FROM labels ORDER BY 1`,
		`SELECT id || ' ' || name FROM signatures ORDER BY 1`,
		`SELECT id || ' ' || email FROM account_identities ORDER BY 1`,
		`SELECT id || ' ' || COALESCE(is_deleting, 0) FROM accounts ORDER BY 1`,
		`SELECT kind || ' ' || COUNT(*) FROM message_mutations GROUP BY kind ORDER BY 1`,
	} {
		rows, err := db.Read().QueryContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out.WriteString(line + "\n")
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

// mcpNamed is an argument that names something: the real value, one that
// differs only as Gofer lets it, and wrong ones.
type mcpNamed struct {
	argument, real, spaced string
	wrong                  []string
}

// Letter case and a character that shows as nothing count in a name.
func mcpName(argument, real, spaced string) mcpNamed {
	return mcpNamed{argument, real, spaced, []string{"", "Other", strings.ToUpper(real), real + "\u200b"}}
}

// Letter case does not count in an address.
func mcpNamedAddress(argument, real string) mcpNamed {
	return mcpNamed{argument, real, " " + strings.ToUpper(real) + " ", []string{"", "other@example.com", real + "\u200b", "Me <" + real + ">"}}
}

// Each deletion names what it deletes. A wrong or missing name refuses the
// call, changes nothing and, for a wrong one, answers with the real one; the
// right one, however it is spaced, deletes.
func TestMCPDeletionsNameWhatTheyDelete(t *testing.T) {
	db, o, call := mcpNamedSession(t, nil, MCPScopeMailRead, MCPScopeMailOrganize, MCPScopeMailSend, MCPScopeSettings, MCPScopeAccounts)
	for _, row := range []struct {
		tool  string
		ids   map[string]any
		names []mcpNamed
	}{
		{"mark_folder_read", map[string]any{"folder_id": "own-inbox"},
			[]mcpNamed{mcpName("folder", "Inbox", " Inbox\n"), mcpNamedAddress("account", "owner@example.com")}},
		{"empty_folder", map[string]any{"folder_id": "own-trash", "confirm": true},
			[]mcpNamed{mcpName("folder", "Trash", "Trash "), mcpNamedAddress("account", "owner@example.com")}},
		// A nested folder, by its path, of an account without an address.
		{"delete_folder", map[string]any{"folder_id": "local-old", "confirm": true},
			[]mcpNamed{mcpName("folder", "Receipts/Old", " Receipts/Old "), mcpName("account", "Local folders", "Local   folders")}},
		{"discard_draft", map[string]any{"account_id": "victim-account", "draft_id": o.draftID},
			[]mcpNamed{mcpName("subject", "Plan for Monday", " Plan  for\r\n Monday ")}},
		{"discard_draft", map[string]any{"account_id": "victim-account", "draft_id": o.noSubjectDraftID},
			[]mcpNamed{mcpName("subject", "(no subject)", " (no  subject)")}},
		{"delete_tag", map[string]any{"tag_id": o.tagID, "confirm": true},
			[]mcpNamed{mcpName("name", "Invoices 2025", "Invoices  2025"), mcpNamedAddress("account", "me@gmail.example")}},
		{"delete_identity", map[string]any{"account_id": "victim-account", "identity_id": o.identityID},
			[]mcpNamed{mcpNamedAddress("email", "sales@example.com")}},
		{"delete_signature", map[string]any{"signature_id": o.signatureID},
			[]mcpNamed{mcpName("name", "Work signature", "\tWork signature")}},
		{"remove_account", map[string]any{"account_id": "family", "confirm": true},
			[]mcpNamed{mcpNamedAddress("account", "family@example.com")}},
	} {
		t.Run(row.tool+" "+row.names[0].real, func(t *testing.T) {
			right := maps.Clone(row.ids)
			for _, n := range row.names {
				right[n.argument] = n.real
			}
			before := mcpNamedState(t, db)
			refused := func(label string, args map[string]any, want ...string) {
				t.Helper()
				_, isErr, text := call(row.tool, args)
				if !isErr {
					t.Fatalf("%s: not refused: %s", label, text)
				}
				for _, w := range want {
					if !strings.Contains(text, w) {
						t.Errorf("%s: the refusal lacks %q: %s", label, w, text)
					}
				}
				if after := mcpNamedState(t, db); after != before {
					t.Fatalf("%s: something changed:\n%s\nwas:\n%s", label, after, before)
				}
			}
			for _, n := range row.names {
				for _, wrong := range n.wrong {
					// A name without letters is the same in capitals.
					if wrong != n.real {
						refused(n.argument+"="+wrong, mcpWith(right, n.argument, wrong), mcpQuotedName(n.real))
					}
				}
				missing := maps.Clone(right)
				delete(missing, n.argument)
				refused(n.argument+" missing", missing, "missing properties", `"`+n.argument+`"`)
				refused(n.argument+" null", mcpWith(right, n.argument, nil), "/properties/"+n.argument, `has type "null", want "string"`)
			}
			spaced := maps.Clone(row.ids)
			for _, n := range row.names {
				spaced[n.argument] = n.spaced
			}
			if _, isErr, text := call(row.tool, spaced); isErr {
				t.Fatalf("the right name: %s", text)
			}
			if mcpNamedState(t, db) == before {
				t.Fatal("the right name changed nothing")
			}
		})
	}
}

// Folders of one name are told apart by their accounts, and two wrong values
// are told at once.
func TestMCPFolderNamesAreCheckedWithTheirAccount(t *testing.T) {
	db, _, call := mcpNamedSession(t, nil, MCPScopeMailRead, MCPScopeMailOrganize, MCPScopeSettings)
	before := mcpNamedState(t, db)
	for _, tc := range []struct {
		folderID, folder, account string
		want                      []string
	}{
		{"own-trash", "Trash", "Local folders", []string{`"owner@example.com"`}},
		{storage.LocalFolderID("local", "trash"), "Trash", "owner@example.com", []string{`"Local folders"`}},
		{"local-old", "Receipts", "owner@example.com", []string{`"Receipts/Old"`, `"Local folders"`}},
	} {
		_, isErr, text := call("empty_folder", map[string]any{"folder_id": tc.folderID, "folder": tc.folder, "account": tc.account, "confirm": true})
		if !isErr {
			t.Fatalf("%+v: not refused: %s", tc, text)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("%+v: the refusal lacks %s: %s", tc, w, text)
			}
		}
	}
	if after := mcpNamedState(t, db); after != before {
		t.Fatalf("something changed:\n%s", after)
	}
}

// A folder is named by its place, as list_folders shows it in path: its name
// only for one at the top of the user's own mailbox. So a shared mailbox's
// Trash and the account's own are not told apart by folder_id alone.
func TestMCPFoldersAreNamedByTheirPlace(t *testing.T) {
	db, _, call := mcpNamedSession(t, nil, MCPScopeMailRead, MCPScopeMailOrganize)
	trash := func(folderID, folder, account string) map[string]any {
		return map[string]any{"folder_id": folderID, "folder": folder, "account": account, "confirm": true}
	}
	for _, tc := range []struct {
		folderID, folder, account, path string
	}{
		{"own-trash", "support@example.com/Trash", "owner@example.com", "Trash"},
		{"support-trash", "Trash", "owner@example.com", "support@example.com/Trash"},
		{"local-old", "Old", "Local folders", "Receipts/Old"},
		{"local-receipts", "Local folders/Receipts", "Local folders", "Receipts"},
	} {
		before := mcpNamedState(t, db)
		tool := "empty_folder"
		args := trash(tc.folderID, tc.folder, tc.account)
		if tc.account == "Local folders" {
			tool = "mark_folder_read"
			delete(args, "confirm")
		}
		_, isErr, text := call(tool, args)
		if !isErr || !strings.Contains(text, "folder must be the folder's path, which is "+mcpQuotedName(tc.path)) {
			t.Errorf("%s as %q: %v %s", tc.folderID, tc.folder, isErr, text)
		}
		if mcpNamedState(t, db) != before {
			t.Errorf("%s as %q: something changed", tc.folderID, tc.folder)
		}
		args["folder"] = tc.path
		if _, isErr, text := call(tool, args); isErr {
			t.Errorf("%s by its path: %s", tc.folderID, text)
		}
	}
}

// A folder renamed after the client read its name is not deleted by the old
// one.
func TestMCPDeletionRefusesAFolderRenamedSinceItWasRead(t *testing.T) {
	db, _, call := mcpNamedSession(t, nil, MCPScopeMailRead, MCPScopeSettings)
	if _, isErr, text := call("rename_folder", map[string]any{"folder_id": "local-receipts", "name": "Contracts"}); isErr {
		t.Fatalf("rename_folder: %s", text)
	}
	before := mcpNamedState(t, db)
	_, isErr, text := call("delete_folder", map[string]any{"folder_id": "local-receipts", "folder": "Receipts", "account": "Local folders", "permanent": true, "confirm": true})
	if !isErr || !strings.Contains(text, `"Contracts"`) || mcpNamedState(t, db) != before {
		t.Fatalf("the old name: %v %s", isErr, text)
	}
}

// Local folders and its Trash are named in the language of the request, as
// list_accounts and list_folders show them.
func TestMCPLocalFoldersAreNamedInTheRequestsLanguage(t *testing.T) {
	db, o, _ := mcpNamedSession(t, nil, MCPScopeMailRead)
	mux := http.NewServeMux()
	o.h.RegisterRoutes(mux)
	localized := o.h.LocaleMiddleware(mux)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Accept-Language", "it")
		localized.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeMailRead, MCPScopeMailOrganize}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)

	var account, folder string
	accounts, _ := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil)
	for _, a := range accounts.Accounts {
		if a.ID == "local" {
			account = a.Name
		}
	}
	trash := storage.LocalFolderID("local", "trash")
	folders, _ := mcpCall[mcpListFoldersOut](t, session, "list_folders", map[string]any{"account_id": "local"})
	for _, f := range folders.Folders {
		if f.ID == trash {
			folder = f.Name
		}
	}
	if account == "" || account == "Local folders" || folder == "" || folder == "Trash" {
		t.Fatalf("no Italian: %q %q", account, folder)
	}
	args := map[string]any{"folder_id": trash, "folder": "Trash", "account": "Local folders"}
	_, result := mcpCall[mcpChangeOut](t, session, "mark_folder_read", args)
	if text := mcpResultText(result); !result.IsError || !strings.Contains(text, mcpQuotedName(account)) || !strings.Contains(text, mcpQuotedName(folder)) {
		t.Fatalf("the English names: %v %s", result.IsError, text)
	}
	args["folder"], args["account"] = folder, account
	if _, result := mcpCall[mcpChangeOut](t, session, "mark_folder_read", args); result.IsError {
		t.Fatalf("the Italian names: %s", mcpResultText(result))
	}
}

// Nothing of another person's, or of a mailbox the token may not reach, is
// named to the caller.
func TestMCPDeletionsDoNotNameWhatTheCallerMayNotSee(t *testing.T) {
	refused := func(t *testing.T, db *storage.DB, call func(string, map[string]any) (map[string]any, bool, string), tool string, args map[string]any, want, secret string) {
		t.Helper()
		before := mcpNamedState(t, db)
		_, isErr, text := call(tool, args)
		if !isErr || !strings.Contains(text, want) || strings.Contains(text, secret) {
			t.Errorf("%s %v: %v %s", tool, args, isErr, text)
		}
		if mcpNamedState(t, db) != before {
			t.Errorf("%s %v: something changed", tool, args)
		}
	}
	t.Run("another person's", func(t *testing.T) {
		db, _, call := mcpNamedSession(t, nil, MCPScopeMailOrganize, MCPScopeMailSend, MCPScopeSettings, MCPScopeAccounts)
		refused(t, db, call, "discard_draft", map[string]any{"account_id": "attacker-account", "draft_id": "<secret@example.com>", "subject": "x"}, "no account with that ID", "Not yours")
		refused(t, db, call, "discard_draft", map[string]any{"account_id": "victim-account", "draft_id": "<secret@example.com>", "subject": "x"}, "no draft with that ID", "Not yours")
		refused(t, db, call, "mark_folder_read", map[string]any{"folder_id": "attacker-inbox", "folder": "x", "account": "x"}, "no folder with that ID", "attacker@")
		refused(t, db, call, "remove_account", map[string]any{"account_id": "attacker-account", "account": "x", "confirm": true}, "no account with that ID", "attacker@")
	})
	t.Run("a mailbox out of reach", func(t *testing.T) {
		db, o, call := mcpNamedSession(t, []string{mcpSharedMailboxKey("victim-account", "support@example.com")}, MCPScopeMailOrganize, MCPScopeMailSend)
		refused(t, db, call, "mark_folder_read", map[string]any{"folder_id": "own-inbox", "folder": "x", "account": "x"}, "not allowed", "Inbox")
		refused(t, db, call, "empty_folder", map[string]any{"folder_id": "own-trash", "folder": "x", "account": "x", "confirm": true}, "not allowed", "Trash")
		refused(t, db, call, "discard_draft", map[string]any{"account_id": "victim-account", "draft_id": o.draftID, "subject": "x"}, "not allowed", "Monday")
		refused(t, db, call, "discard_draft", map[string]any{"account_id": "victim-account", "draft_id": "12", "subject": "x"}, "delete_messages", "Monday")
	})
}

// A token limited to a shared mailbox is told the real names there, the
// address of the account that opens it included: list_accounts and
// list_folders show it those.
func TestMCPLimitedTokenIsToldOnlyTheNamesItIsShown(t *testing.T) {
	db, _, call := mcpNamedSession(t, []string{mcpSharedMailboxKey("victim-account", "support@example.com")}, MCPScopeMailRead, MCPScopeMailOrganize, MCPScopeMailSend)
	for tool, name := range map[string]string{"list_accounts": `"email":"owner@example.com"`, "list_folders": `"path":"support@example.com/Inbox"`} {
		if _, isErr, text := call(tool, map[string]any{}); isErr || !strings.Contains(text, name) {
			t.Fatalf("%s does not show %s: %s", tool, name, text)
		}
	}
	_, err := db.SaveDraftMessage(t.Context(), storage.DraftMessageInput{AccountID: "victim-account", FolderID: "support-drafts",
		InternetMessageID: "<support-draft@example.com>", FromEmail: "support@example.com", Subject: "Refund", Snippet: "Sorry."})
	if err != nil {
		t.Fatal(err)
	}
	before := mcpNamedState(t, db)
	for _, tc := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"mark_folder_read", map[string]any{"folder_id": "support-inbox", "folder": "x", "account": "x"}, []string{`"support@example.com/Inbox"`, `"owner@example.com"`}},
		{"discard_draft", map[string]any{"account_id": "victim-account", "draft_id": "<support-draft@example.com>", "subject": "x"}, []string{`"Refund"`}},
	} {
		_, isErr, text := call(tc.tool, tc.args)
		for _, want := range tc.want {
			if !isErr || !strings.Contains(text, want) {
				t.Errorf("%s: %v %s", tc.tool, isErr, text)
			}
		}
	}
	if mcpNamedState(t, db) != before {
		t.Fatal("something changed")
	}
}

// Two accounts keep a label of one name each: the account says whose goes.
func TestMCPTagIsNamedWithItsAccount(t *testing.T) {
	db, o, call := mcpNamedSession(t, nil, MCPScopeSettings)
	ctx := t.Context()
	mcpAddAccount(t, db, "google-work", providers.ProviderGmail, "work@gmail.example", 7)
	var workTag string
	if err := db.UpsertLabels(ctx, []storage.LabelInput{{AccountID: "google-work", Name: "Invoices 2025", ProviderID: "Label_2", ProviderType: storage.LabelProviderGmail}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT id FROM labels WHERE account_id = 'google-work'`).Scan(&workTag); err != nil {
		t.Fatal(err)
	}
	before := mcpNamedState(t, db)
	for _, tc := range []struct{ tagID, account, real string }{
		{o.tagID, "work@gmail.example", "me@gmail.example"},
		{workTag, "me@gmail.example", "work@gmail.example"},
	} {
		_, isErr, text := call("delete_tag", map[string]any{"tag_id": tc.tagID, "name": "Invoices 2025", "account": tc.account, "confirm": true})
		if !isErr || !strings.Contains(text, "account must be the account's address, which is "+mcpQuotedName(tc.real)) {
			t.Errorf("%s as %s: %v %s", tc.real, tc.account, isErr, text)
		}
	}
	if mcpNamedState(t, db) != before {
		t.Fatal("something changed")
	}
	if _, isErr, text := call("delete_tag", map[string]any{"tag_id": o.tagID, "name": "Invoices 2025", "account": "me@gmail.example", "confirm": true}); isErr {
		t.Fatalf("by its own account: %s", text)
	}
}

// A listed draft has a message ID and no draft ID: discard_draft says so, and
// delete_messages takes it to Trash.
func TestMCPListedDraftGoesToTrashWithDeleteMessages(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailRead, MCPScopeMailSend, MCPScopeMailOrganize)
	saved, isErr, text := call("save_draft", map[string]any{"subject": "Plan for Friday", "body": "See you."})
	if isErr {
		t.Fatalf("save_draft: %s", text)
	}
	listed, isErr, text := call("list_messages", map[string]any{"folder_id": "own-drafts"})
	if isErr {
		t.Fatalf("list_messages: %s", text)
	}
	id := listed["messages"].([]any)[0].(map[string]any)["id"].(string)
	if id == saved["draft_id"] {
		t.Fatalf("the listed ID is the draft's: %s", id)
	}
	_, isErr, text = call("discard_draft", map[string]any{"account_id": "victim-account", "draft_id": id, "subject": "Plan for Friday"})
	if !isErr || !strings.Contains(text, "not a message's ID") || !strings.Contains(text, "delete_messages") {
		t.Fatalf("discard_draft with a message ID: %v %s", isErr, text)
	}
	if got := mcpInFolders(t, db, id); got[0] != "own-drafts" {
		t.Fatalf("a refused call left the draft in %q", got[0])
	}
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{id}}); isErr {
		t.Fatalf("delete_messages: %s", text)
	}
	if got := mcpInFolders(t, db, id); got[0] != "own-trash" {
		t.Fatalf("the draft is in %q, want own-trash", got[0])
	}
	if moves := mcpQueued(t, db, storage.MessageMutationMove); moves != 1 {
		t.Fatalf("%d moves queued for the mail server, want 1", moves)
	}
}
