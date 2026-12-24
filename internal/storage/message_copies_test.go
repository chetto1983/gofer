package storage

import (
	"errors"
	"fmt"
	"testing"
)

// Every copy in the mailbox goes, whatever a copy is to its provider: on IMAP
// each folder is one, on Gmail the folders with one provider ID are one, and in
// Local folders the message itself goes with the last.
func TestDeleteMailboxCopies(t *testing.T) {
	for _, tc := range []struct {
		provider string
		copies   map[string]string // provider ID by folder
		queued   int
	}{
		{"imap", map[string]string{"inbox": "", "archive": ""}, 2},
		{"gmail", map[string]string{"inbox": "g1", "archive": "g1", "projects": "g2"}, 2},
		{"outlook", map[string]string{"inbox": "o1", "archive": ""}, 2},
		{"local", map[string]string{"inbox": "", "archive": ""}, 0},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			db, messageID := seedMoveMutationTest(t, tc.provider)
			ctx := t.Context()
			for folder, copyID := range tc.copies {
				if _, err := db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id, remote_message_id, synced_at) VALUES (?, ?, NULLIF(?, ''), CURRENT_TIMESTAMP)
					ON CONFLICT(message_id, folder_id) DO UPDATE SET remote_message_id = excluded.remote_message_id`, messageID, folder, copyID); err != nil {
					t.Fatal(err)
				}
			}
			count := func(query string, args ...any) (n int) {
				t.Helper()
				if err := db.Read().QueryRow(query, args...).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if _, err := db.DeleteMailboxCopiesAndQueueForUser(ctx, []MailboxMessage{{ID: messageID}}, "someone-else"); !errors.Is(err, ErrMessageElsewhere) {
				t.Fatalf("another user's message: %v", err)
			}
			if _, err := db.DeleteMailboxCopiesAndQueueForUser(ctx, []MailboxMessage{{ID: messageID}, {ID: 987654}}, "default"); !errors.Is(err, ErrMessageElsewhere) || count(`SELECT COUNT(*) FROM message_folder_state WHERE is_deleted = 0`) != len(tc.copies) {
				t.Fatalf("beside a message that is gone: %v", err)
			}
			gone, err := db.DeleteMailboxCopiesAndQueueForUser(ctx, []MailboxMessage{{ID: messageID}}, "default")
			if err != nil || len(gone) != len(tc.copies) {
				t.Fatalf("deleted %+v, %v", gone, err)
			}
			if shown := count(`SELECT COUNT(*) FROM message_folder_state WHERE is_deleted = 0`); shown != 0 {
				t.Errorf("%d copies left", shown)
			}
			if queued := count(`SELECT COUNT(*) FROM message_mutations WHERE kind = ?`, MessageMutationDelete); queued != tc.queued {
				t.Errorf("%d deletions queued, want %d", queued, tc.queued)
			}
			if kept := count(`SELECT COUNT(*) FROM messages WHERE id = ?`, messageID); (kept == 0) != (tc.provider == "local") {
				t.Errorf("%d rows left of the message", kept)
			}
		})
	}
}

// Deleting in one mailbox never takes a copy of another. Outlook copies that
// the server has not named yet can't be told apart, so nothing is deleted then.
func TestDeleteMailboxCopiesStaysInItsMailbox(t *testing.T) {
	for _, tc := range []struct {
		name, provider, ownID, sharedID string
		ok                              bool
	}{
		{"imap", "imap", "", "", true},
		{"outlook", "outlook", "o1", "o2", true},
		{"outlook, not named yet", "outlook", "", "", false},
	} {
		for _, mailbox := range []string{"", "support@example.com"} {
			t.Run(tc.name+" "+mailbox, func(t *testing.T) {
				db, messageID := seedMoveMutationTest(t, tc.provider)
				ctx := t.Context()
				if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "support", AccountID: "acc", RemoteID: "Shared/support", Name: "INBOX", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"}}); err != nil {
					t.Fatal(err)
				}
				for folder, copyID := range map[string]string{"inbox": tc.ownID, "support": tc.sharedID} {
					if _, err := db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id, remote_message_id, synced_at) VALUES (?, ?, NULLIF(?, ''), CURRENT_TIMESTAMP)
						ON CONFLICT(message_id, folder_id) DO UPDATE SET remote_message_id = excluded.remote_message_id`, messageID, folder, copyID); err != nil {
						t.Fatal(err)
					}
				}
				_, err := db.DeleteMailboxCopiesAndQueueForUser(ctx, []MailboxMessage{{ID: messageID, SharedMailbox: mailbox}}, "default")
				copies, listErr := db.MessageCopiesForUser(ctx, messageID, "default")
				if listErr != nil {
					t.Fatal(listErr)
				}
				if !tc.ok {
					if err == nil || len(copies) != 2 {
						t.Fatalf("%v, copies left %+v", err, copies)
					}
					return
				}
				if err != nil || len(copies) != 1 || copies[0].SharedMailbox == mailbox {
					t.Fatalf("%v, copies left %+v", err, copies)
				}
				if _, err := db.DeleteMailboxCopiesAndQueueForUser(ctx, []MailboxMessage{{ID: messageID, SharedMailbox: mailbox}}, "default"); !errors.Is(err, ErrMessageElsewhere) {
					t.Fatalf("again, with a copy only in the other mailbox: %v", err)
				}
			})
		}
	}
}

// A move whose Trash is gone is a failure of its own: the messages did not
// move meanwhile.
func TestMoveToAFolderThatIsGone(t *testing.T) {
	db, messageID := seedMoveMutationTest(t, "imap")
	for destination, elsewhere := range map[string]bool{"no-such-folder": false, "archive": true} {
		move := MessageMove{MessageIDs: []int64{messageID}, SourceFolderID: "inbox", DestinationFolderID: destination}
		if elsewhere {
			move.SourceFolderID = "projects"
		}
		if err := db.MoveMessageGroupsAndQueueForUser(t.Context(), []MessageMove{move}, "default"); err == nil || errors.Is(err, ErrMessageElsewhere) != elsewhere {
			t.Error(fmt.Errorf("from %s to %s: %w", move.SourceFolderID, destination, err))
		}
	}
}
