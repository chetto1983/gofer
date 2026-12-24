package handler

import (
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A scheduled message of a managed user is kept by the deletions and canceled
// by discard_draft, in the user's own store.
func TestManagedMCPWaitingSendIsKeptAndCanceled(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, managedMCPAlex, "alex", "alex@example.org", "Lunch on Friday?")
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, result := mcpCall[map[string]any](t, alex, tool, args)
		return out, result.IsError, mcpResultText(result)
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: "alex-trash", AccountID: mailbox.accountID, RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true}})
	})
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute).Format(time.RFC3339)
	if _, isErr, text := call("send_message", map[string]any{"from": "alex@example.org", "to": []string{"sam@example.net"}, "subject": "Offer", "body": "Here it is.", "send_at": at}); isErr {
		t.Fatalf("send_message: %s", text)
	}
	sends := func() (waiting string, n int) {
		t.Helper()
		f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
			return db.Read().QueryRowContext(t.Context(), `SELECT COALESCE(MAX(message_id), ''), COUNT(*) FROM outgoing_sends WHERE status = 'pending'`).Scan(&waiting, &n)
		})
		return waiting, n
	}
	waiting, n := sends()
	if n != 1 {
		t.Fatalf("%d sends waiting, want 1", n)
	}
	for tool, args := range map[string]map[string]any{
		"delete_messages":          {"message_ids": []string{waiting}},
		"delete_messages_for_good": {"message_ids": []string{waiting}, "subjects": []string{"Offer"}},
		"move_messages":            {"message_ids": []string{waiting}, "folder_id": "trash"},
	} {
		if _, isErr, text := call(tool, args); !isErr || !strings.Contains(text, "waiting to be sent: "+waiting) {
			t.Errorf("%s: %v %s", tool, isErr, text)
		}
	}
	message, isErr, text := call("read_message", map[string]any{"message_id": waiting})
	if isErr {
		t.Fatalf("read_message: %s", text)
	}
	if _, isErr, text := call("discard_draft", map[string]any{"account_id": mailbox.accountID, "draft_id": message["internet_message_id"], "subject": "Offer"}); isErr {
		t.Fatalf("discard_draft: %s", text)
	}
	if _, n := sends(); n != 0 {
		t.Fatalf("%d sends still wait", n)
	}
}
