package handler

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpDraftsSession saves a draft, and a message that waits two hours to be
// sent, and returns their message IDs, which list_messages shows as the only
// ones they have.
func mcpDraftsSession(t *testing.T) (db *storage.DB, draft, waiting string, call func(string, map[string]any) (map[string]any, bool, string)) {
	t.Helper()
	_, db, _, call = mcpWriteSession(t, MCPScopeMailRead, MCPScopeMailSend, MCPScopeMailOrganize)
	listed := func() []string {
		t.Helper()
		out, isErr, text := call("list_messages", map[string]any{"folder_id": "own-drafts"})
		if isErr {
			t.Fatalf("list_messages: %s", text)
		}
		var ids []string
		for _, m := range out["messages"].([]any) {
			ids = append(ids, m.(map[string]any)["id"].(string))
		}
		return ids
	}
	if _, isErr, text := call("save_draft", map[string]any{"subject": "Plan for Friday", "body": "See you."}); isErr {
		t.Fatalf("save_draft: %s", text)
	}
	draft = listed()[0]
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute).Format(time.RFC3339)
	if _, isErr, text := call("send_message", map[string]any{"from": "owner@example.com", "to": []string{"sam@example.net"}, "subject": "Offer", "body": "Here it is.", "send_at": at}); isErr {
		t.Fatalf("send_message: %s", text)
	}
	for _, id := range listed() {
		if id != draft {
			waiting = id
		}
	}
	if waiting == "" {
		t.Fatal("the waiting message is not listed in Drafts")
	}
	return db, draft, waiting, call
}

// mcpWaitingSends counts the messages still to be sent.
func mcpWaitingSends(t *testing.T, db *storage.DB) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM outgoing_sends WHERE status IN ('pending', 'sending')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A draft known only from list_messages is discarded by the ID read_message
// shows for it, and a message waiting to be sent is then not sent.
func TestMCPListedDraftIsDiscardedByItsInternetMessageID(t *testing.T) {
	db, draft, waiting, call := mcpDraftsSession(t)
	for _, tc := range []struct {
		id, subject string
		stillWaits  int
	}{{draft, "Plan for Friday", 1}, {waiting, "Offer", 0}} {
		_, isErr, text := call("discard_draft", map[string]any{"account_id": "victim-account", "draft_id": tc.id, "subject": tc.subject, "account": "owner@example.com"})
		if !isErr || !strings.Contains(text, "not a message's ID") || !strings.Contains(text, "internet_message_id") || strings.Contains(text, "delete_messages") {
			t.Fatalf("discard_draft with a message ID: %v %s", isErr, text)
		}
		message, isErr, text := call("read_message", map[string]any{"message_id": tc.id})
		if isErr {
			t.Fatalf("read_message: %s", text)
		}
		if _, isErr, text := call("discard_draft", map[string]any{"account_id": "victim-account", "draft_id": message["internet_message_id"], "subject": tc.subject, "account": "owner@example.com"}); isErr {
			t.Fatalf("discard_draft %s: %s", tc.subject, text)
		}
		if got := mcpInFolders(t, db, tc.id); got[0] != "" {
			t.Fatalf("%s is still in %q", tc.subject, got[0])
		}
		if n := mcpWaitingSends(t, db); n != tc.stillWaits {
			t.Fatalf("after discarding %s, %d messages wait to be sent, want %d", tc.subject, n, tc.stillWaits)
		}
	}
}

// discard_draft says so when its message is already leaving, and changes
// nothing.
func TestMCPDiscardDraftRefusesAMessageBeingSent(t *testing.T) {
	db, draft, waiting, call := mcpDraftsSession(t)
	message, isErr, text := call("read_message", map[string]any{"message_id": waiting})
	if isErr {
		t.Fatalf("read_message: %s", text)
	}
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE outgoing_sends SET status = ?`, storage.OutgoingSendSending); err != nil {
		t.Fatal(err)
	}
	before, folders := mcpNamedState(t, db), mcpInFolders(t, db, draft, waiting)
	_, isErr, text = call("discard_draft", map[string]any{"account_id": "victim-account", "draft_id": message["internet_message_id"], "subject": "Offer", "account": "owner@example.com"})
	if !isErr || !strings.Contains(text, "cannot be stopped") {
		t.Fatalf("discard_draft of a message being sent: %v %s", isErr, text)
	}
	if after := mcpInFolders(t, db, draft, waiting); !slices.Equal(folders, after) || mcpNamedState(t, db) != before {
		t.Fatalf("something changed: %v, was %v", after, folders)
	}
}

// mcpInFolders is the folder that shows each message, or several with commas,
// "" for one that none shows.
func mcpInFolders(t *testing.T, db *storage.DB, ids ...string) []string {
	t.Helper()
	var out []string
	for _, id := range ids {
		var folder string
		if err := db.Read().QueryRowContext(t.Context(), `SELECT COALESCE(GROUP_CONCAT(folder_id), '') FROM (SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0 ORDER BY folder_id)`, id).Scan(&folder); err != nil {
			t.Fatal(err)
		}
		out = append(out, folder)
	}
	return out
}
