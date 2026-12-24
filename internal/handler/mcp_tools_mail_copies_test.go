package handler

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpAddCopy shows a message in one more folder, as mail sent to oneself is in
// Sent and in the Inbox. Without a UID it is a copy the server has not named
// yet, such as one just moved there.
func mcpAddCopy(t *testing.T, db *storage.DB, id, folderID string, uid int) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO message_folder_state (message_id, folder_id, remote_uid, synced_at) VALUES (?, ?, NULLIF(?, 0), CURRENT_TIMESTAMP)`, id, folderID, uid); err != nil {
		t.Fatal(err)
	}
}

// A person approves deleting a message, not one of its folders: every copy of
// it goes, and it counts as one.
func TestMCPDeleteForGoodDeletesEveryCopy(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	deletions := 0
	for _, tc := range []struct {
		name, first, second string
		uid                 int
	}{
		{"sent to oneself", "own-inbox", "own-sent", 7},
		{"the one received is in Trash, not synced yet", "own-sent", "own-trash", 0},
		{"the one sent is in Trash", "own-inbox", "own-trash", 8},
		{"also in a shared mailbox", "own-inbox", "support-inbox", 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, kept := mcpSaveSubject(t, db, tc.first, "Notes to self"), mcpSaveSubject(t, db, tc.first, "Notes to self")
			mcpAddCopy(t, db, id, tc.second, tc.uid)
			out, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{"Notes to self"}})
			if isErr || out["result"].(map[string]any)["updated"] != 1.0 {
				t.Fatalf("delete_messages_for_good: %s", text)
			}
			if got := mcpInFolders(t, db, id, kept); !slices.Equal(got, []string{"", tc.first}) {
				t.Fatalf("the messages are in %q", got)
			}
			// Each copy is a message of its own on the mail server.
			if deletions += 2; mcpQueued(t, db, storage.MessageMutationDelete) != deletions {
				t.Fatalf("%d deletions queued, want %d", mcpQueued(t, db, storage.MessageMutationDelete), deletions)
			}
		})
	}
}

// A mailbox the user turned off is not theirs to see here, so what it holds
// stays.
func TestMCPDeleteForGoodLeavesAMailboxTurnedOff(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	id := mcpSaveSubject(t, db, "own-inbox", "Notes to self")
	mcpAddCopy(t, db, id, "support-inbox", 7)
	if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	if _, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{"Notes to self"}}); isErr || mcpInFolders(t, db, id)[0] != "support-inbox" {
		t.Fatalf("%s, the message is in %q", text, mcpInFolders(t, db, id))
	}
	if _, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{ticket}, "subjects": []string{"Ticket"}}); !isErr || !strings.Contains(text, "no message with that ID") || mcpInFolders(t, db, ticket)[0] != "support-inbox" {
		t.Fatalf("a message in no other folder: %v %s", isErr, text)
	}
}

// delete_messages takes one copy to Trash, as it always did, but not when the
// message has a copy there: which of the two is meant is not known.
func TestMCPDeleteMessagesRefusesACopyInTrash(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	id, other := mcpSaveSubject(t, db, "own-inbox", "Notes to self"), mcpSaveSubject(t, db, "own-inbox", "The report")
	mcpAddCopy(t, db, id, "own-sent", 7)
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{id}}); isErr || mcpInFolders(t, db, id)[0] != "own-sent,own-trash" {
		t.Fatalf("%s, the message is in %q", text, mcpInFolders(t, db, id))
	}
	moves := mcpQueued(t, db, storage.MessageMutationMove)
	refused := func(args map[string]any) {
		t.Helper()
		_, isErr, text := call("delete_messages", args)
		if !isErr || !strings.Contains(text, "In Trash: "+id) || !strings.Contains(text, "delete_messages_for_good") {
			t.Errorf("%v: %v %s", args, isErr, text)
		}
		if got := mcpInFolders(t, db, id, other); !slices.Equal(got, []string{"own-sent,own-trash", "own-inbox"}) || mcpQueued(t, db, storage.MessageMutationMove) != moves || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
			t.Fatalf("%v: the messages are in %q", args, got)
		}
	}
	refused(map[string]any{"message_ids": []string{id}})
	refused(map[string]any{"message_ids": []string{other, id}})
	// In a conversation the message in Trash is named, not the one asked for.
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET thread_id = 'notes' WHERE id IN (?, ?)`, id, other); err != nil {
		t.Fatal(err)
	}
	refused(map[string]any{"message_ids": []string{other}, "thread": true})
}

// A token that reaches one of a message's two mailboxes deletes neither copy.
func TestMCPDeleteForGoodChecksEveryCopysMailbox(t *testing.T) {
	own, support := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	for _, tc := range []struct {
		mailboxes []string
		allowed   bool
	}{{[]string{own}, false}, {[]string{support}, false}, {[]string{own, support}, true}} {
		t.Run(fmt.Sprint(tc.mailboxes), func(t *testing.T) {
			_, db, _, call := mcpWriteSessionFor(t, tc.mailboxes, MCPScopeMailOrganize)
			id := mcpSaveSubject(t, db, "own-inbox", "Notes to self")
			mcpAddCopy(t, db, id, "support-inbox", 7)
			_, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{"?"}})
			if !isErr || strings.Contains(text, "Notes") != tc.allowed {
				t.Fatalf("with another subject: %v %s", isErr, text)
			}
			_, isErr, text = call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{"Notes to self"}})
			want := "own-inbox,support-inbox"
			if tc.allowed {
				want = ""
			}
			if isErr == tc.allowed || strings.Contains(text, "not allowed to reach") == tc.allowed || mcpInFolders(t, db, id)[0] != want {
				t.Fatalf("%v %s, the message is in %q", isErr, text, mcpInFolders(t, db, id))
			}
		})
	}
}

// A permanent deletion that cannot be made for one message is made for none,
// and says so.
func TestMCPDeleteForGoodDeletesAllOrNone(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	first, second := mcpSaveSubject(t, db, "own-inbox", "First"), mcpSaveSubject(t, db, "own-trash", "Second")
	if _, err := db.Write().Exec(`CREATE TRIGGER reject_delete BEFORE INSERT ON message_mutations WHEN NEW.kind = 'delete' AND NEW.message_id = ` + second + ` BEGIN SELECT RAISE(ABORT, 'reject delete'); END`); err != nil {
		t.Fatal(err)
	}
	_, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{first, second}, "subjects": []string{"First", "Second"}})
	if !isErr || !strings.Contains(text, "nothing was deleted") {
		t.Errorf("a deletion that failed: %v %s", isErr, text)
	}
	if got := mcpInFolders(t, db, first, second); !slices.Equal(got, []string{"own-inbox", "own-trash"}) || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
		t.Fatalf("the messages are in %q", got)
	}
}
