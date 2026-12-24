package storage

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
)

// MessageCopy is one folder that shows a message. Mail sent to oneself is one
// message with two of them, Sent and Inbox, and so is mail that reached the
// person and a shared mailbox of the same account.
type MessageCopy struct {
	MessageID     int64
	AccountID     string
	FolderID      string
	FolderRole    string // as effectiveFolderRoleSQL gives it
	SharedMailbox string // the shared mailbox the folder is in, "" for the account's own
}

// MessageCopiesForUser lists every copy of one of the user's messages, none
// for a message that is not theirs. A copy in a shared mailbox the user turned
// off is left out, as everywhere else.
func (db *DB) MessageCopiesForUser(ctx context.Context, messageID int64, userID string) ([]MessageCopy, error) {
	return messageCopies(ctx, db.Read(), userID, messageID)
}

func messageCopies(ctx context.Context, q rowsQueryer, userID string, messageID int64) ([]MessageCopy, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT m.id, m.account_id, f.id, `+effectiveFolderRoleSQL("f")+`, f.shared_mailbox
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		JOIN message_folder_state mfs ON mfs.message_id = m.id
		JOIN folders f ON f.id = mfs.folder_id
		WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0 AND mfs.is_deleted = 0
		  AND `+sharedMailboxOnSQL("f")+`
		ORDER BY f.shared_mailbox, f.id`, messageID, strings.TrimSpace(userID))
	if err != nil {
		return nil, fmt.Errorf("list message copies: %w", err)
	}
	defer rows.Close()
	var copies []MessageCopy
	for rows.Next() {
		var c MessageCopy
		if err := rows.Scan(&c.MessageID, &c.AccountID, &c.FolderID, &c.FolderRole, &c.SharedMailbox); err != nil {
			return nil, err
		}
		copies = append(copies, c)
	}
	return copies, rows.Err()
}

// MailboxMessage is a message as one mailbox has it: the account's own, or with
// SharedMailbox a shared one.
type MailboxMessage struct {
	ID            int64
	SharedMailbox string
}

// MessageSyncingError is why DeleteMailboxCopiesAndQueueForUser deleted
// nothing: the provider has not named a copy of the message yet.
type MessageSyncingError struct{ MessageID int64 }

func (e *MessageSyncingError) Error() string {
	return fmt.Sprintf("message %d is still being synced: try again in a moment", e.MessageID)
}

// DeleteMailboxCopiesAndQueueForUser deletes messages for good from every
// folder of their mailbox that shows them, all of them or none, and returns the
// copies deleted. A message with no copy left there is ErrMessageElsewhere, and
// one with a copy its provider has yet to name MessageSyncingError. Copies in
// other mailboxes stay.
func (db *DB) DeleteMailboxCopiesAndQueueForUser(ctx context.Context, messages []MailboxMessage, userID string) ([]MessageCopy, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, fmt.Errorf("message owner is required")
	}
	var gone []MessageCopy
	err := db.permanentlyDeleteAndQueue(ctx, func(tx *sql.Tx, deleted *permanentDeletes) error {
		for _, message := range messages {
			copies, err := messageCopies(ctx, tx, userID, message.ID)
			if err != nil {
				return err
			}
			copies = slices.DeleteFunc(copies, func(c MessageCopy) bool { return c.SharedMailbox != message.SharedMailbox })
			if len(copies) == 0 {
				return fmt.Errorf("delete message %d: %w", message.ID, ErrMessageElsewhere)
			}
			// Before the first delete, which hides the copies this looks for.
			for _, c := range copies {
				if err := checkCopyNamedTx(ctx, tx, c); err != nil {
					return err
				}
			}
			left := copies
			for _, c := range copies {
				// Gmail's labels are folders of one copy, which the first
				// delete took from all of them.
				if !slices.Contains(left, c) {
					continue
				}
				if err := permanentlyDeleteMessagesTx(ctx, tx, []int64{message.ID}, c.FolderID, userID, deleted); err != nil {
					return err
				}
				if left, err = messageCopies(ctx, tx, userID, message.ID); err != nil {
					return err
				}
			}
			gone = append(gone, copies...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gone, nil
}

// checkCopyNamedTx refuses to delete a copy its provider has not named yet when
// the message has any other, shown in a mailbox turned off or deleted here
// already: GetMessageMutationInfoForReplay would give the delete that one's ID.
// IMAP finds a copy by its folder, and Local folders have no server.
func checkCopyNamedTx(ctx context.Context, tx *sql.Tx, c MessageCopy) error {
	var provider string
	var unnamed, others bool
	if err := tx.QueryRowContext(ctx, `
		SELECT a.provider, `+providerCopyIDSQL("mfs")+` = '', EXISTS (
			SELECT 1 FROM message_folder_state other
			WHERE other.message_id = mfs.message_id AND other.folder_id != mfs.folder_id
			  AND (other.is_deleted = 0 OR `+providerCopyIDSQL("other")+` != ''))
		FROM message_folder_state mfs
		JOIN messages m ON m.id = mfs.message_id
		JOIN accounts a ON a.id = m.account_id
		WHERE mfs.message_id = ? AND mfs.folder_id = ?`, c.MessageID, c.FolderID).Scan(&provider, &unnamed, &others); err != nil {
		return fmt.Errorf("look for the other copies of message %d: %w", c.MessageID, err)
	}
	switch messageMutationProviderType(provider) {
	case MessageMutationProviderIMAP, MessageMutationProviderLocal:
		return nil
	}
	if unnamed && others {
		return &MessageSyncingError{MessageID: c.MessageID}
	}
	return nil
}
