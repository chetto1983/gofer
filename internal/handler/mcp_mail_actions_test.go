package handler

import (
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Mail operations say who started each change: a change an MCP client asked
// for is not one the person made in Gofer.
func TestMCPMailChangesAreRecordedAsMCP(t *testing.T) {
	f := newManagedMCPFixture(t)
	alex := f.session(t, managedMCPAlex)
	mailbox := f.seedMailbox(t, alex, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?")
	if _, result := mcpCall[mcpChangeOut](t, alex, "tag_messages", map[string]any{"message_ids": []string{mailbox.messageIDs[0]}, "tag": "Travel"}); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	if _, result := mcpCall[mcpChangeOut](t, alex, "mark_messages", map[string]any{"message_ids": []string{mailbox.messageIDs[0]}, "read": true}); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		rows, err := db.Read().QueryContext(t.Context(), `
			SELECT action_kind, action_source FROM message_mutations
			UNION ALL SELECT action_kind, action_source FROM label_mutation_queue`)
		if err != nil {
			return err
		}
		defer rows.Close()
		kinds := map[string]bool{}
		for rows.Next() {
			var kind, source string
			if err := rows.Scan(&kind, &source); err != nil {
				return err
			}
			if source != storage.MailActionSourceMCP {
				t.Errorf("a %s change is recorded as started by %q, want %q", kind, source, storage.MailActionSourceMCP)
			}
			kinds[kind] = true
		}
		if !kinds[storage.MailActionLabelAdd] || !kinds[storage.MailActionMarkRead] {
			t.Errorf("queued changes are %v, want the tag and the read mark", kinds)
		}
		return rows.Err()
	})
}
