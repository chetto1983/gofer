package handler

import (
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func mcpWriteSession(t *testing.T, scopes ...string) (*Handler, *storage.DB, string, func(string, map[string]any) (map[string]any, bool, string)) {
	t.Helper()
	return mcpWriteSessionFor(t, nil, scopes...)
}

// mcpWriteSessionFor is mcpWriteSession with a token that may reach only
// mailboxes (all of them when empty).
func mcpWriteSessionFor(t *testing.T, mailboxes []string, scopes ...string) (*Handler, *storage.DB, string, func(string, map[string]any) (map[string]any, bool, string)) {
	t.Helper()
	h, db, srv := mcpTestServer(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "own-sent", AccountID: "victim-account", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "own-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: "own-trash", AccountID: "victim-account", RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
		{ID: "support-drafts", AccountID: "victim-account", RemoteID: "Shared Folders/support@example.com/Drafts", Name: "Drafts", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "drafts"},
		{ID: "support-trash", AccountID: "victim-account", RemoteID: "Shared Folders/support@example.com/Trash", Name: "Trash", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "trash"},
	}); err != nil {
		t.Fatal(err)
	}
	// From addresses for shared mailboxes are made only once chosen.
	if err := db.MergeUISettings(ctx, "owner", map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "victim-account", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A message in the shared mailbox, sent to the person only.
	if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "support-inbox", InternetMessageID: "<ticket@example.net>", FromName: "Customer", FromEmail: "customer@example.net", Subject: "Ticket", Snippet: "Please help", ToRecipients: []storage.Recipient{{Email: "owner@example.com"}}}); err != nil {
		t.Fatal(err)
	}
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: scopes, Mailboxes: mailboxes})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, r := mcpCall[map[string]any](t, session, tool, args)
		return out, r.IsError, mcpResultText(r)
	}
	id, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<ticket@example.net>")
	return h, db, strconv.FormatInt(id, 10), call
}

func TestMCPOrganizeMail(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	ctx := t.Context()

	if _, isErr, text := call("mark_messages", map[string]any{"message_ids": []string{ticket}, "read": false, "starred": true}); isErr {
		t.Fatalf("mark_messages: %s", text)
	}
	var read, starred int
	_ = db.Read().QueryRowContext(ctx, `SELECT is_read, is_starred FROM message_folder_state WHERE message_id = ? AND folder_id = 'support-inbox'`, ticket).Scan(&read, &starred)
	if read != 0 || starred != 1 {
		t.Fatalf("read=%d starred=%d", read, starred)
	}

	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}, "permanent": true}); !isErr || !strings.Contains(text, "confirm") {
		t.Fatalf("permanent delete without confirm: %v %s", isErr, text)
	}
	// Deleted from a shared mailbox, it goes to that mailbox's Trash.
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}}); isErr {
		t.Fatalf("delete_messages: %s", text)
	}
	var folder string
	_ = db.Read().QueryRowContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, ticket).Scan(&folder)
	if folder != "support-trash" {
		t.Fatalf("deleted message is in %q, want the shared mailbox's Trash", folder)
	}
	if _, isErr, text := call("move_messages", map[string]any{"message_ids": []string{ticket}, "folder_id": "own-inbox"}); isErr {
		t.Fatalf("move_messages: %s", text)
	}
	if _, isErr, _ := call("send_message", map[string]any{"to": []string{"a@example.net"}, "subject": "x", "body": "y"}); !isErr {
		t.Fatal("sent without the mail.send scope")
	}
}

func TestMCPSendAsASharedMailbox(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()

	out, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": []string{"Customer <customer@example.net>"}, "body": "We are on it."})
	if isErr {
		t.Fatalf("reply: %s", text)
	}
	if out["from"] != "support@example.com" || out["subject"] != "Re: Ticket" || out["status"] != "sending" || out["send_id"] == "" {
		t.Fatalf("reply = %+v", out)
	}
	send, err := db.GetOutgoingSend(ctx, out["send_id"].(string))
	if err != nil || send.EnvelopeFrom != "support@example.com" || len(send.EnvelopeRecipients) != 1 || send.EnvelopeRecipients[0] != "customer@example.net" {
		t.Fatalf("queued reply = %+v, %v", send, err)
	}
	if mime := string(send.MIMEData); !strings.Contains(mime, "In-Reply-To: <ticket@example.net>") || !strings.Contains(mime, "> Please help") {
		t.Fatalf("reply MIME:\n%s", mime)
	}

	draft, isErr, text := call("save_draft", map[string]any{"from": "support@example.com", "to": []string{"b@example.net"}, "subject": "Later", "body": "draft"})
	if isErr || draft["draft_id"] == "" {
		t.Fatalf("save_draft: %+v %s", draft, text)
	}
	draftID, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", draft["draft_id"].(string))
	var folder string
	_ = db.Read().QueryRowContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ?`, draftID).Scan(&folder)
	if folder != "support-drafts" {
		t.Fatalf("draft is in %q, want the shared mailbox's Drafts", folder)
	}

	out, isErr, text = call("send_message", map[string]any{
		"to": []string{"c@example.net"}, "subject": "Report", "body": "Attached.",
		"attachments": []map[string]any{{"filename": "report.txt", "content_base64": "aGVsbG8="}},
	})
	if isErr || out["from"] != "owner@example.com" {
		t.Fatalf("send_message: %+v %s", out, text)
	}
	send, _ = db.GetOutgoingSend(ctx, out["send_id"].(string))
	if !strings.Contains(string(send.MIMEData), "report.txt") {
		t.Fatal("attachment missing from the message")
	}
	if _, isErr, _ := call("send_message", map[string]any{"subject": "nobody"}); !isErr {
		t.Fatal("sent a message without recipients")
	}
	status, isErr, text := call("get_send_status", map[string]any{"send_id": out["send_id"]})
	if isErr || status["result"] == nil {
		t.Fatalf("get_send_status: %+v %s", status, text)
	}
}

// mcpSaveMessage puts a message in the person's own inbox and returns its ID.
func mcpSaveMessage(t *testing.T, db *storage.DB, internetID, from string, to, cc []string) string {
	t.Helper()
	in := storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-inbox", InternetMessageID: internetID, FromEmail: from, Subject: "Lunch on Friday?", Snippet: "Shall we?"}
	for _, address := range to {
		in.ToRecipients = append(in.ToRecipients, storage.Recipient{Email: address})
	}
	for _, address := range cc {
		in.CCRecipients = append(in.CCRecipients, storage.Recipient{Email: address})
	}
	if _, err := db.SaveDraftMessage(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", internetID)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

// mcpWritten counts the sends queued and the messages stored, drafts
// included.
func mcpWritten(t *testing.T, db *storage.DB) int {
	t.Helper()
	var sends, messages int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM outgoing_sends), (SELECT COUNT(*) FROM messages)`).Scan(&sends, &messages); err != nil {
		t.Fatal(err)
	}
	return sends + messages
}

// mcpQueuedTo is who the send a tool reported goes to, sorted.
func mcpQueuedTo(t *testing.T, db *storage.DB, out map[string]any) []string {
	t.Helper()
	id, _ := out["send_id"].(string)
	send, err := db.GetOutgoingSend(t.Context(), id)
	if err != nil {
		t.Fatalf("queued send %q: %v", id, err)
	}
	got := slices.Clone(send.EnvelopeRecipients)
	slices.Sort(got)
	return got
}

// mcpListTools is what tools/list shows a token holding scopes.
func mcpListTools(t *testing.T, scopes ...string) []*mcp.Tool {
	t.Helper()
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := mcpConnect(t, srv, secret).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return tools.Tools
}

func TestMCPSendToolsDeclareRecipientFields(t *testing.T) {
	want := map[string][]any{
		"send_message":     {"to", "cc", "bcc"},
		"forward_message":  {"to", "cc"},
		"reply_to_message": {"recipients", "cc"},
		"create_event":     {"guests"},
		"update_event":     {"guests"},
	}
	declared := 0
	for _, tool := range mcpListTools(t, MCPScopeMailSend, MCPScopeCalendarManage) {
		fields, ok := tool.Meta[mcpRecipientFieldsKey]
		if !ok {
			if want[tool.Name] != nil {
				t.Errorf("%s declares no recipient_fields", tool.Name)
			}
			continue
		}
		if list, _ := fields.([]any); !slices.Equal(list, want[tool.Name]) {
			t.Errorf("%s recipient_fields = %v, want %v", tool.Name, fields, want[tool.Name])
		}
		declared++
	}
	if declared != len(want) {
		t.Errorf("%d tools declare recipient_fields, want %d", declared, len(want))
	}
}

func TestMCPSaveDraftIsClosedWorld(t *testing.T) {
	for _, tool := range mcpListTools(t, MCPScopeMailSend) {
		if tool.Name != "save_draft" {
			continue
		}
		a := tool.Annotations
		if a == nil || a.OpenWorldHint == nil || *a.OpenWorldHint || a.DestructiveHint == nil || *a.DestructiveHint {
			t.Fatalf("save_draft annotations = %+v", a)
		}
		return
	}
	t.Fatal("save_draft is not listed")
}

func TestMCPReplyRecipientsMismatchRefused(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	before := mcpWritten(t, db)
	// A draft is checked too: sending it later goes to the addresses it holds.
	for _, draftOnly := range []bool{false, true} {
		_, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "recipients": []string{"blake@example.net"}, "body": "Sure.", "draft_only": draftOnly,
			"attachments": []map[string]any{{"filename": "menu.txt", "content_base64": "aGVsbG8="}}})
		if !isErr || !strings.Contains(text, "alex@example.net") {
			t.Fatalf("draft_only %v: %v %s", draftOnly, isErr, text)
		}
	}
	if after := mcpWritten(t, db); after != before {
		t.Fatalf("a refused reply wrote %d messages or sends", after-before)
	}
}

func TestMCPReplyRecipientsCompareAddressesOnly(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "recipients": []string{"Alex <ALEX@EXAMPLE.NET>", "alex@example.net"}, "body": "Sure."})
	if isErr {
		t.Fatalf("reply: %s", text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"alex@example.net"}) {
		t.Fatalf("queued to %v", got)
	}
}

func TestMCPReplyRecipientsMatchReplyAll(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com", "casey@example.net"}, []string{"dana@example.net"})
	before := mcpWritten(t, db)
	if _, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "reply_all": true, "recipients": []string{"alex@example.net", "casey@example.net"}, "body": "Sure."}); !isErr || !strings.Contains(text, "dana@example.net") {
		t.Fatalf("reply to all without its Cc: %v %s", isErr, text)
	}
	if after := mcpWritten(t, db); after != before {
		t.Fatalf("a refused reply wrote %d messages or sends", after-before)
	}
	// The user's own address is not one the reply goes to, so naming it
	// changes nothing.
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "reply_all": true, "recipients": []string{"alex@example.net", "casey@example.net", "dana@example.net", "owner@example.com"}, "body": "Sure."})
	if isErr {
		t.Fatalf("reply to all: %s", text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"alex@example.net", "casey@example.net", "dana@example.net"}) {
		t.Fatalf("queued to %v", got)
	}

	// A message the user sent is answered to its recipients.
	sent := mcpSaveMessage(t, db, "<sent@example.com>", "owner@example.com", []string{"blake@example.net"}, nil)
	if _, isErr, text := call("reply_to_message", map[string]any{"message_id": sent, "recipients": []string{"owner@example.com"}, "body": "And?"}); !isErr || !strings.Contains(text, "blake@example.net") {
		t.Fatalf("reply to the user's own message, to the user: %v %s", isErr, text)
	}
	out, isErr, text = call("reply_to_message", map[string]any{"message_id": sent, "recipients": []string{"blake@example.net"}, "body": "And?"})
	if isErr {
		t.Fatalf("reply to the user's own message: %s", text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"blake@example.net"}) {
		t.Fatalf("queued to %v", got)
	}
}

func TestMCPReplyRecipientsRequired(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	before := mcpWritten(t, db)
	if _, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "body": "Sure."}); !isErr || !strings.Contains(text, "validating") || !strings.Contains(text, "recipients") {
		t.Fatalf("reply without recipients: %v %s", isErr, text)
	}
	for _, recipients := range []any{nil, []string{}} {
		if _, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": recipients, "body": "Sure."}); !isErr || (!strings.Contains(text, "customer@example.net") && !strings.Contains(text, "validating")) {
			t.Fatalf("reply with recipients %v: %v %s", recipients, isErr, text)
		}
	}
	if after := mcpWritten(t, db); after != before {
		t.Fatalf("a refused reply wrote %d messages or sends", after-before)
	}
}
