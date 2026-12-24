package storage

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// setMessageCopies shows the message in each folder, as the copy with that
// provider ID, or as one the provider has not named yet for "".
func setMessageCopies(t *testing.T, db *DB, messageID int64, copies map[string]string) {
	t.Helper()
	for folder, copyID := range copies {
		if _, err := db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id, remote_message_id, synced_at) VALUES (?, ?, NULLIF(?, ''), CURRENT_TIMESTAMP)
			ON CONFLICT(message_id, folder_id) DO UPDATE SET remote_message_id = excluded.remote_message_id`, messageID, folder, copyID); err != nil {
			t.Fatal(err)
		}
	}
}

// queuedDeleteTargets is the copy each queued delete removes on the server
// when it is replayed: its provider ID, or on IMAP its folder.
func queuedDeleteTargets(t *testing.T, db *DB) []string {
	t.Helper()
	rows, err := db.Read().Query(`SELECT id FROM message_mutations WHERE kind = ?`, MessageMutationDelete)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	targets := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		mutation, err := db.GetMessageMutationInternal(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		info, err := db.GetMessageMutationInfoForReplay(t.Context(), mutation)
		if err != nil || info == nil {
			t.Fatalf("replay of %+v: %v", mutation, err)
		}
		target := info.RemoteMessageID
		if info.AccountProvider == "imap" {
			target = info.FolderID
		}
		targets = append(targets, target)
	}
	slices.Sort(targets)
	return targets
}

// Every copy in the mailbox goes, whatever a copy is to its provider: on IMAP
// each folder is one, on Gmail the folders with one provider ID are one, and in
// Local folders the message itself goes with the last.
func TestDeleteMailboxCopies(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		copies         map[string]string // provider ID by folder
		deleted        []string          // as queuedDeleteTargets gives them
	}{
		{"imap", "imap", map[string]string{"inbox": "", "archive": ""}, []string{"archive", "inbox"}},
		{"gmail", "gmail", map[string]string{"inbox": "g1", "archive": "g1", "projects": "g2"}, []string{"g1", "g2"}},
		{"outlook", "outlook", map[string]string{"inbox": "o1", "archive": "o2"}, []string{"o1", "o2"}},
		// The only copy there is can't be taken for another.
		{"outlook, not named yet", "outlook", map[string]string{"inbox": ""}, []string{""}},
		{"local", "local", map[string]string{"inbox": "", "archive": ""}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, messageID := seedMoveMutationTest(t, tc.provider)
			ctx := t.Context()
			setMessageCopies(t, db, messageID, tc.copies)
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
			if got := queuedDeleteTargets(t, db); !slices.Equal(got, tc.deleted) {
				t.Errorf("the server is asked to delete %q, want %q", got, tc.deleted)
			}
			if kept := count(`SELECT COUNT(*) FROM messages WHERE id = ?`, messageID); (kept == 0) != (tc.provider == "local") {
				t.Errorf("%d rows left of the message", kept)
			}
		})
	}
}

// seedSharedCopyTest is seedMoveMutationTest with a shared mailbox, whose inbox
// is the folder "support".
func seedSharedCopyTest(t *testing.T, provider string) (*DB, int64) {
	t.Helper()
	db, messageID := seedMoveMutationTest(t, provider)
	if err := db.UpsertFolders(t.Context(), []UpsertFolderInput{{ID: "support", AccountID: "acc", RemoteID: "Shared/support", Name: "INBOX", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"}}); err != nil {
		t.Fatal(err)
	}
	return db, messageID
}

// Deleting in one mailbox never takes a copy of another, neither here nor on
// the server.
func TestDeleteMailboxCopiesStaysInItsMailbox(t *testing.T) {
	for _, tc := range []struct {
		provider, ownID, sharedID, mailbox, deleted string
	}{
		{"imap", "", "", "", "inbox"},
		{"imap", "", "", "support@example.com", "support"},
		{"jmap", "a1", "z:a1", "", "a1"},
		{"jmap", "a1", "z:a1", "support@example.com", "z:a1"},
		// The copy that stays may lack its ID.
		{"jmap", "a1", "", "", "a1"},
		{"jmap", "", "z:a1", "support@example.com", "z:a1"},
	} {
		t.Run(fmt.Sprintf("%s %q %q in %q", tc.provider, tc.ownID, tc.sharedID, tc.mailbox), func(t *testing.T) {
			db, messageID := seedSharedCopyTest(t, tc.provider)
			ctx := t.Context()
			setMessageCopies(t, db, messageID, map[string]string{"inbox": tc.ownID, "support": tc.sharedID})
			_, err := db.DeleteMailboxCopiesAndQueueForUser(ctx, []MailboxMessage{{ID: messageID, SharedMailbox: tc.mailbox}}, "default")
			copies, listErr := db.MessageCopiesForUser(ctx, messageID, "default")
			if listErr != nil {
				t.Fatal(listErr)
			}
			if err != nil || len(copies) != 1 || copies[0].SharedMailbox == tc.mailbox {
				t.Fatalf("%v, copies left %+v", err, copies)
			}
			if got := queuedDeleteTargets(t, db); !slices.Equal(got, []string{tc.deleted}) {
				t.Fatalf("the server is asked to delete %q, want %q", got, tc.deleted)
			}
			if _, err := db.DeleteMailboxCopiesAndQueueForUser(ctx, []MailboxMessage{{ID: messageID, SharedMailbox: tc.mailbox}}, "default"); !errors.Is(err, ErrMessageElsewhere) {
				t.Fatalf("again, with a copy only in the other mailbox: %v", err)
			}
		})
	}
}

// A queued delete of a copy the provider has not named yet is replayed with
// another copy's ID when there is one, and would delete that copy instead. So
// nothing is deleted until the sync has named it.
func TestDeleteMailboxCopiesWaitsForACopysName(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		copies         map[string]string
		mailbox        string
		prepare        string // SQL run before the delete
	}{
		{"own one, beside a shared one", "jmap", map[string]string{"inbox": "", "support": "z:a1"}, "", ""},
		{"own one, beside one in a mailbox turned off", "jmap", map[string]string{"inbox": "", "support": "z:a1"}, "", `INSERT INTO shared_mailboxes (account_id, email, enabled) VALUES ('acc', 'support@example.com', 0)`},
		{"shared one, beside the own one", "jmap", map[string]string{"inbox": "a1", "support": ""}, "support@example.com", ""},
		{"neither named", "jmap", map[string]string{"inbox": "", "support": ""}, "", ""},
		{"sent to oneself", "outlook", map[string]string{"inbox": "o1", "archive": ""}, "", ""},
		{"sent to oneself, neither named", "outlook", map[string]string{"inbox": "", "archive": ""}, "", ""},
		{"beside one deleted already", "outlook", map[string]string{"inbox": "o1", "archive": ""}, "", `UPDATE message_folder_state SET is_deleted = 1 WHERE folder_id = 'inbox'`},
		{"gmail", "gmail", map[string]string{"inbox": "g1", "archive": ""}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, messageID := seedSharedCopyTest(t, tc.provider)
			setMessageCopies(t, db, messageID, tc.copies)
			if tc.prepare != "" {
				if result, err := db.Write().Exec(tc.prepare); err != nil {
					t.Fatal(err)
				} else if n, _ := result.RowsAffected(); n != 1 {
					t.Fatalf("%s changed %d rows", tc.prepare, n)
				}
			}
			shown := func() (n int) {
				t.Helper()
				if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE is_deleted = 0`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := shown()
			_, err := db.DeleteMailboxCopiesAndQueueForUser(t.Context(), []MailboxMessage{{ID: messageID, SharedMailbox: tc.mailbox}}, "default")
			var syncing *MessageSyncingError
			if !errors.As(err, &syncing) || syncing.MessageID != messageID {
				t.Errorf("not refused as still being synced: %v", err)
			}
			if got := queuedDeleteTargets(t, db); shown() != before || len(got) != 0 {
				t.Errorf("%d of %d copies left, and the server is asked to delete %q", shown(), before, got)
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
