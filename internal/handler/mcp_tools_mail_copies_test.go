package handler

import (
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

// mcpAddSalesMailbox gives the account a second shared mailbox.
func mcpAddSalesMailbox(t *testing.T, db *storage.DB) {
	t.Helper()
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "sales-inbox", AccountID: "victim-account", RemoteID: "Shared Folders/sales@example.com/INBOX", Name: "INBOX", Role: "custom", Selectable: true, SharedMailbox: "sales@example.com", SharedRole: "inbox"},
	}); err != nil {
		t.Fatal(err)
	}
}

// A person approves deleting a message, not one of its folders: every copy in
// its mailbox goes, and it counts as one. The card does not speak of a mailbox
// shared with others, so a copy there stays when the person has one of their
// own, and the answer names it.
func TestMCPDeleteForGoodDeletesTheMailboxsCopies(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	mcpAddSalesMailbox(t, db)
	deletions := 0
	for _, tc := range []struct {
		name    string
		folders []string // the last without a UID, not synced yet
		left    string
		stillIn []any
	}{
		{"sent to oneself", []string{"own-inbox", "own-sent"}, "", nil},
		{"the one received is in Trash", []string{"own-sent", "own-trash"}, "", nil},
		{"the one sent is in Trash", []string{"own-trash", "own-sent"}, "", nil},
		{"also in a shared mailbox", []string{"own-sent", "own-inbox", "support-inbox"}, "support-inbox", []any{"support@example.com"}},
		{"the shared one has the UID", []string{"support-inbox", "own-inbox"}, "support-inbox", []any{"support@example.com"}},
		{"also in two shared mailboxes", []string{"own-inbox", "support-inbox", "support-trash", "sales-inbox"}, "sales-inbox,support-inbox,support-trash", []any{"sales@example.com", "support@example.com"}},
		{"in a shared mailbox alone", []string{"support-inbox"}, "", nil},
		{"twice in one shared mailbox", []string{"support-inbox", "support-trash"}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, kept := mcpSaveSubject(t, db, tc.folders[0], "Notes to self"), mcpSaveSubject(t, db, "own-inbox", "Notes to self")
			for i, folder := range tc.folders[1:] {
				uid := 7 + i
				if i == len(tc.folders)-2 {
					uid = 0
				}
				mcpAddCopy(t, db, id, folder, uid)
			}
			out, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{id, kept}, "subjects": []string{"Notes to self", "?"}})
			if !isErr || mcpInFolders(t, db, id)[0] == "" {
				t.Fatalf("with another subject: %s", text)
			}
			out, isErr, text = call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{"Notes to self"}})
			result, _ := out["result"].(map[string]any)
			if isErr || result["updated"] != 1.0 {
				t.Fatalf("delete_messages_for_good: %s", text)
			}
			if got := mcpInFolders(t, db, id, kept); !slices.Equal(got, []string{tc.left, "own-inbox"}) {
				t.Fatalf("the messages are in %q", got)
			}
			still, _ := result["still_in"].(map[string]any)
			if got, _ := still[id].([]any); !slices.Equal(got, tc.stillIn) || len(still) != min(len(tc.stillIn), 1) {
				t.Errorf("still_in = %v, want %v", result["still_in"], tc.stillIn)
			}
			// Each copy is a message of its own on the mail server.
			gone := len(tc.folders)
			if tc.left != "" {
				gone -= strings.Count(tc.left, ",") + 1
			}
			if deletions += gone; mcpQueued(t, db, storage.MessageMutationDelete) != deletions {
				t.Fatalf("%d deletions queued, want %d", mcpQueued(t, db, storage.MessageMutationDelete), deletions)
			}
		})
	}
}

// Of a message in two shared mailboxes and none of the person's own, nothing
// says which was meant.
func TestMCPDeleteForGoodRefusesTwoSharedMailboxes(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	mcpAddSalesMailbox(t, db)
	id, other := mcpSaveSubject(t, db, "support-inbox", "Offer"), mcpSaveSubject(t, db, "own-inbox", "The report")
	mcpAddCopy(t, db, id, "sales-inbox", 7)
	_, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{other, id}, "subjects": []string{"The report", "Offer"}})
	for _, want := range []string{"nothing was deleted", id, "sales@example.com", "support@example.com"} {
		if !isErr || !strings.Contains(text, want) {
			t.Errorf("the refusal lacks %q: %v %s", want, isErr, text)
		}
	}
	if got := mcpInFolders(t, db, id, other); !slices.Equal(got, []string{"sales-inbox,support-inbox", "own-inbox"}) || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
		t.Fatalf("the messages are in %q", got)
	}
	// With one of them turned off, the other is the only one there is.
	if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	if _, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{"Offer"}}); isErr || strings.Contains(text, "support@") || mcpInFolders(t, db, id)[0] != "support-inbox" {
		t.Fatalf("%s, the message is in %q", text, mcpInFolders(t, db, id))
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
	for _, args := range []map[string]any{
		{"message_ids": []string{id}},
		{"message_ids": []string{other, id}},
		{"message_ids": []string{id}, "thread": true},
		{"message_ids": []string{other, id}, "thread": true},
	} {
		_, isErr, text := call("delete_messages", args)
		if !isErr || !strings.Contains(text, "In Trash: "+id) || !strings.Contains(text, "delete_messages_for_good") {
			t.Errorf("%v: %v %s", args, isErr, text)
		}
		if got := mcpInFolders(t, db, id, other); !slices.Equal(got, []string{"own-sent,own-trash", "own-inbox"}) || mcpQueued(t, db, storage.MessageMutationMove) != moves || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
			t.Fatalf("%v: the messages are in %q", args, got)
		}
	}
}

// Someone who trashes a conversation may have trashed a part of it before:
// that part stays in Trash and the rest joins it. Only when the message they
// name is there already is the call refused.
func TestMCPDeleteMessagesLeavesAConversationsTrashAlone(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	first, second, trashed := mcpSaveSubject(t, db, "own-inbox", "Lunch"), mcpSaveSubject(t, db, "own-inbox", "Re: Lunch"), mcpSaveSubject(t, db, "own-trash", "Re: Lunch")
	// Received in the Inbox and, by another way, trashed already.
	twice := mcpSaveSubject(t, db, "own-inbox", "Re: Lunch")
	mcpAddCopy(t, db, twice, "own-trash", 7)
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET thread_id = 'lunch' WHERE id IN (?, ?, ?, ?)`, first, second, trashed, twice); err != nil {
		t.Fatal(err)
	}
	everywhere := func() []string { return mcpInFolders(t, db, first, second, trashed, twice) }
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{trashed}, "thread": true}); !isErr || !strings.Contains(text, "In Trash: "+trashed) || !slices.Equal(everywhere(), []string{"own-inbox", "own-inbox", "own-trash", "own-inbox,own-trash"}) {
		t.Fatalf("naming the one in Trash: %v %s, now in %q", isErr, text, everywhere())
	}
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{first}, "thread": true}); isErr {
		t.Fatalf("naming one in the Inbox: %s", text)
	}
	inTrash := []string{"own-trash", "own-trash", "own-trash", "own-trash"}
	if !slices.Equal(everywhere(), inTrash) {
		t.Fatalf("the conversation is in %q", everywhere())
	}
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{first}, "thread": true}); !isErr || !strings.Contains(text, "In Trash: "+first) {
		t.Fatalf("with all of it in Trash: %v %s", isErr, text)
	}
	if !slices.Equal(everywhere(), inTrash) || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
		t.Fatalf("the conversation is in %q, %d deletions queued", everywhere(), mcpQueued(t, db, storage.MessageMutationDelete))
	}
}

// A token deletes only in a mailbox it may reach, and is told of a copy in
// another without being told whose.
func TestMCPDeleteForGoodInTheTokensMailboxes(t *testing.T) {
	own, support := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	for _, tc := range []struct {
		name            string
		mailboxes       []string
		folders         []string
		left            string
		answer, without string
	}{
		{"its own, another in a shared one", []string{own}, []string{"own-inbox", "support-inbox"}, "support-inbox", "another mailbox", "support@"},
		{"both", []string{own, support}, []string{"own-inbox", "support-inbox"}, "support-inbox", "support@example.com", "another mailbox"},
		{"the shared one, another of the person's own", []string{support}, []string{"own-inbox", "support-inbox"}, "own-inbox,support-inbox", "not allowed to reach", "Notes"},
		{"one of two shared ones", []string{support}, []string{"support-inbox", "sales-inbox"}, "sales-inbox,support-inbox", "another mailbox", "sales@"},
		{"neither of two shared ones", []string{own}, []string{"support-inbox", "sales-inbox"}, "sales-inbox,support-inbox", "not allowed to reach", "support@"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, _, call := mcpWriteSessionFor(t, tc.mailboxes, MCPScopeMailOrganize)
			mcpAddSalesMailbox(t, db)
			id := mcpSaveSubject(t, db, tc.folders[0], "Notes to self")
			mcpAddCopy(t, db, id, tc.folders[1], 7)
			_, isErr, text := call("delete_messages_for_good", map[string]any{"message_ids": []string{id}, "subjects": []string{"Notes to self"}})
			if refused := strings.Contains(tc.left, ","); isErr != refused || !strings.Contains(text, tc.answer) || strings.Contains(text, tc.without) || mcpInFolders(t, db, id)[0] != tc.left {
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

// On JMAP the server names each copy, and the delete of one it has not named
// yet would reach another: the call is refused until it is.
func TestMCPDeleteForGoodWaitsForACopysName(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	id, other := mcpSaveSubject(t, db, "own-sent", "Notes to self"), mcpSaveSubject(t, db, "own-inbox", "The report")
	mcpAddCopy(t, db, id, "support-inbox", 0)
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`UPDATE accounts SET provider = 'jmap' WHERE id = 'victim-account'`)
	run(`UPDATE message_folder_state SET remote_message_id = 'z:a1' WHERE message_id = ? AND folder_id = 'support-inbox'`, id)
	args := map[string]any{"message_ids": []string{other, id}, "subjects": []string{"The report", "Notes to self"}}
	_, isErr, text := call("delete_messages_for_good", args)
	for _, want := range []string{"nothing was deleted", "message " + id, "still being synced", "try again in a moment"} {
		if !isErr || !strings.Contains(text, want) {
			t.Errorf("the refusal lacks %q: %v %s", want, isErr, text)
		}
	}
	if got := mcpInFolders(t, db, id, other); !slices.Equal(got, []string{"own-sent,support-inbox", "own-inbox"}) || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
		t.Fatalf("the messages are in %q", got)
	}
	run(`UPDATE message_folder_state SET remote_message_id = 'a1' WHERE message_id = ? AND folder_id = 'own-sent'`, id)
	out, isErr, text := call("delete_messages_for_good", args)
	result, _ := out["result"].(map[string]any)
	still, _ := result["still_in"].(map[string]any)
	if left, _ := still[id].([]any); isErr || !slices.Equal(left, []any{"support@example.com"}) || !slices.Equal(mcpInFolders(t, db, id, other), []string{"support-inbox", ""}) {
		t.Fatalf("once named: %s, the messages are in %q", text, mcpInFolders(t, db, id, other))
	}
	if n := mcpQueued(t, db, storage.MessageMutationDelete); n != 2 {
		t.Fatalf("%d deletions queued, want 2", n)
	}
}

// What others put in a shared mailbox's Trash does not keep a person from
// trashing their own copy. Their own Trash does: the copy left to take would be
// the shared one, on a call made twice.
func TestMCPDeleteMessagesLooksInTheMailboxsTrash(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailOrganize)
	id := mcpSaveSubject(t, db, "own-inbox", "Offer")
	mcpAddCopy(t, db, id, "support-trash", 7)
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{id}}); isErr || mcpInFolders(t, db, id)[0] != "own-trash,support-trash" {
		t.Fatalf("%s, the message is in %q", text, mcpInFolders(t, db, id))
	}
	twice := mcpSaveSubject(t, db, "own-inbox", "Offer")
	mcpAddCopy(t, db, twice, "support-inbox", 7)
	for i, refused := range []bool{false, true} {
		if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{twice}}); isErr != refused || mcpInFolders(t, db, twice)[0] != "own-trash,support-inbox" {
			t.Fatalf("call %d: %v %s, the message is in %q", i+1, isErr, text, mcpInFolders(t, db, twice))
		}
	}
	for _, folders := range [][]string{{"support-inbox", "own-trash"}, {"support-inbox", "support-trash"}} {
		id := mcpSaveSubject(t, db, folders[0], "Offer")
		mcpAddCopy(t, db, id, folders[1], 0)
		before := mcpInFolders(t, db, id)
		if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{id}}); !isErr || !strings.Contains(text, "In Trash: "+id) || !slices.Equal(mcpInFolders(t, db, id), before) {
			t.Errorf("in %q: %v %s, now in %q", before, isErr, text, mcpInFolders(t, db, id))
		}
	}
}
