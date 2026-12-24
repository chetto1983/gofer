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
		_, isErr, text := call("discard_draft", map[string]any{"account_id": "victim-account", "draft_id": tc.id, "subject": tc.subject})
		if !isErr || !strings.Contains(text, "not a message's ID") || !strings.Contains(text, "internet_message_id") || strings.Contains(text, "delete_messages") {
			t.Fatalf("discard_draft with a message ID: %v %s", isErr, text)
		}
		message, isErr, text := call("read_message", map[string]any{"message_id": tc.id})
		if isErr {
			t.Fatalf("read_message: %s", text)
		}
		if _, isErr, text := call("discard_draft", map[string]any{"account_id": "victim-account", "draft_id": message["internet_message_id"], "subject": tc.subject}); isErr {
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

// Moving or deleting a message leaves its sending in place, so both deleting
// tools refuse the whole call for a message still to be sent, and name
// discard_draft.
func TestMCPDeletingRefusesAMessageWaitingToBeSent(t *testing.T) {
	db, draft, waiting, call := mcpDraftsSession(t)
	refused := func(tool string, args map[string]any) {
		t.Helper()
		before, folders := mcpNamedState(t, db), mcpInFolders(t, db, draft, waiting)
		_, isErr, text := call(tool, args)
		if !isErr || !strings.Contains(text, "discard_draft") || !strings.Contains(text, "waiting to be sent: "+waiting) {
			t.Errorf("%s %v: %v %s", tool, args, isErr, text)
		}
		if after := mcpInFolders(t, db, draft, waiting); !slices.Equal(folders, after) || mcpNamedState(t, db) != before {
			t.Fatalf("%s %v: something changed: %v, was %v", tool, args, after, folders)
		}
	}
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET thread_id = 'friday' WHERE id IN (?, ?)`, draft, waiting); err != nil {
		t.Fatal(err)
	}
	setStatus := func(status string) {
		t.Helper()
		if _, err := db.Write().ExecContext(t.Context(), `UPDATE outgoing_sends SET status = ?`, status); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{storage.OutgoingSendPending, storage.OutgoingSendSending} {
		setStatus(status)
		for _, ids := range [][]string{{waiting}, {draft, waiting}} {
			refused("delete_messages", map[string]any{"message_ids": ids})
		}
		// Named by another message of its conversation in the same folder.
		refused("delete_messages", map[string]any{"message_ids": []string{draft}, "thread": true})
		refused("delete_messages_for_good", map[string]any{"message_ids": []string{draft, waiting}, "subjects": []string{"Plan for Friday", "Offer"}})
	}

	// A send that stopped for good is not waiting: its message can go.
	setStatus(storage.OutgoingSendFailed)
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{waiting}}); isErr {
		t.Fatalf("delete_messages of a failed send: %s", text)
	}
}
