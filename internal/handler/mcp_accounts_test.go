package handler

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestMCPManageAccounts(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeAccounts, MCPScopeMailRead}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, r := mcpCall[map[string]any](t, session, tool, args)
		return out, r.IsError, mcpResultText(r)
	}

	if out, isErr, text := call("add_account", map[string]any{"email": "new@example.com"}); !isErr || !strings.Contains(text, "password") {
		t.Fatalf("add without password: %+v %s", out, text)
	}
	out, isErr, text := call("add_account", map[string]any{
		"email": "new@example.com", "name": "Team", "password": "secret",
		"imap_host": "imap.example.com", "smtp_host": "smtp.example.com", "skip_test": true, "color": "#ff0000",
	})
	if isErr {
		t.Fatalf("add_account: %s", text)
	}
	account := out["account"].(map[string]any)
	id := account["id"].(string)
	if account["email"] != "new@example.com" || account["name"] != "Team" || account["color"] != "#ff0000" {
		t.Fatalf("added = %+v", account)
	}
	// The password is kept encrypted, never shown.
	if strings.Contains(text, "secret") {
		t.Fatal("the password came back")
	}
	if dup, isErr, _ := call("add_account", map[string]any{"email": "new@example.com", "password": "x", "imap_host": "imap.example.com", "smtp_host": "smtp.example.com", "skip_test": true}); !isErr {
		t.Fatalf("added the same mailbox twice: %+v", dup)
	}

	if out, isErr, text := call("update_account", map[string]any{"account_id": id, "name": "Team Mail", "imap_port": 1993}); isErr || out["name"] != "Team Mail" {
		t.Fatalf("update_account: %+v %s", out, text)
	}
	data, err := h.accountStore.GetEditData(t.Context(), id)
	if err != nil || data.IMAPPort != 1993 || data.IMAPHost != "imap.example.com" || data.SMTPHost != "smtp.example.com" {
		t.Fatalf("after update: %+v %v", data, err)
	}
	if out, isErr, text := call("set_account_services", map[string]any{"account_id": id, "mail": false}); isErr || out["mail_sync"] != false {
		t.Fatalf("set_account_services: %+v %s", out, text)
	}
	if _, isErr, text := call("set_account_color", map[string]any{"account_id": id, "color": "not a color"}); !isErr {
		t.Fatalf("bad color accepted: %s", text)
	}
	if _, isErr, _ := call("update_account", map[string]any{"account_id": "attacker-account", "name": "mine"}); !isErr {
		t.Fatal("changed another user's account")
	}
	if _, isErr, text := call("reorder_accounts", map[string]any{"account_ids": []string{id, "victim-account"}}); isErr {
		t.Fatalf("reorder: %s", text)
	}

	test, isErr, text := call("test_account_connection", map[string]any{"email": "new@example.com", "imap_host": "127.0.0.1", "imap_port": 1, "smtp_host": "127.0.0.1", "smtp_port": 1, "password": "x"})
	if isErr || test["ok"] != false {
		t.Fatalf("test against nothing: %+v %s", test, text)
	}

	if _, isErr, text := call("remove_account", map[string]any{"account_id": id}); !isErr || !strings.Contains(text, "confirm") {
		t.Fatalf("remove without confirm: %s", text)
	}
	if _, isErr, text := call("remove_account", map[string]any{"account_id": id, "confirm": true}); isErr {
		t.Fatalf("remove: %s", text)
	}
}

// The account tools name every connection security the server takes, so a
// client can ask for plaintext where an administrator allowed it.
func TestMCPAccountToolsNameEveryConnectionSecurity(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeAccounts}})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := mcpConnect(t, srv, secret).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, tool := range tools.Tools {
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		raw, _ := json.Marshal(tool.InputSchema)
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"imap_security", "smtp_security"} {
			property, ok := schema.Properties[field]
			if !ok {
				continue
			}
			checked++
			words := strings.FieldsFunc(property.Description, func(r rune) bool { return !unicode.IsLetter(r) })
			for _, mode := range []string{transport.TLSModeImplicit, transport.TLSModeStartTLS, transport.TLSModePlaintext} {
				if !slices.Contains(words, mode) {
					t.Errorf("%s %s: %q does not name %s", tool.Name, field, property.Description, mode)
				}
			}
		}
	}
	// add_account, update_account and test_account_connection, two each.
	if checked != 6 {
		t.Fatalf("%d security fields described, want 6", checked)
	}
}

// A connection test from MCP goes through the add-account wizard's route,
// so it follows the same rules: an account type the person may not add is
// not tested at all, and the answer says why.
func TestMCPConnectionTestFollowsTheWizardsRules(t *testing.T) {
	h, db, srv := mcpTestServer(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeAccounts}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	setTestMailList(t, db, policy.MailAccountTypes, "dav")
	settings := map[string]any{"email": "new@example.com", "imap_host": "imap.example.com", "smtp_host": "smtp.example.com", "password": "x"}

	test, r := mcpCall[map[string]any](t, session, "test_account_connection", settings)
	if r.IsError || test["ok"] != false || !strings.Contains(fmt.Sprint(test["message"]), "doesn't allow") {
		t.Fatalf("test_account_connection with IMAP not allowed = %+v %s", test, mcpResultText(r))
	}
	settings["name"] = "Team"
	if _, r := mcpCall[map[string]any](t, session, "add_account", settings); !r.IsError || !strings.Contains(mcpResultText(r), "doesn't allow") {
		t.Fatalf("add_account with IMAP not allowed: %s", mcpResultText(r))
	}
}
