package storage

import (
	"errors"
	"fmt"
	"testing"
)

// Every copy of a message goes, whatever a copy is to its provider: on IMAP
// each folder is one, on Gmail the folders with one provider ID are one, and in
// Local folders the message itself goes with the last.
func TestDeleteEveryCopy(t *testing.T) {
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
			if _, err := db.DeleteEveryCopyAndQueueForUser(ctx, []int64{messageID}, "someone-else"); !errors.Is(err, ErrMessageElsewhere) {
				t.Fatalf("another user's message: %v", err)
			}
			if _, err := db.DeleteEveryCopyAndQueueForUser(ctx, []int64{messageID, 987654}, "default"); !errors.Is(err, ErrMessageElsewhere) || count(`SELECT COUNT(*) FROM message_folder_state WHERE is_deleted = 0`) != len(tc.copies) {
				t.Fatalf("beside a message that is gone: %v", err)
			}
			gone, err := db.DeleteEveryCopyAndQueueForUser(ctx, []int64{messageID, messageID}, "default")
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
