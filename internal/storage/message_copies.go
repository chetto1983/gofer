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

// DeleteMailboxCopiesAndQueueForUser deletes messages for good from every
// folder of their mailbox that shows them, all of them or none, and returns the
// copies deleted. A message with no copy left there is ErrMessageElsewhere.
// Copies in other mailboxes stay.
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
			left := copies
			for _, c := range copies {
				// Gmail's labels are folders of one copy, which the first
				// delete took from all of them.
				if c.SharedMailbox != message.SharedMailbox || !slices.Contains(left, c) {
					continue
				}
				if err := permanentlyDeleteMessagesTx(ctx, tx, []int64{message.ID}, c.FolderID, userID, deleted); err != nil {
					return err
				}
				if left, err = messageCopies(ctx, tx, userID, message.ID); err != nil {
					return err
				}
			}
			found := false
			for _, c := range copies {
				if c.SharedMailbox == message.SharedMailbox {
					found = true
					gone = append(gone, c)
				} else if !slices.Contains(left, c) {
					// Outlook and JMAP copies without a provider ID yet
					// look like one copy to the delete.
					return fmt.Errorf("message %d also has a copy in another mailbox, which can't be told apart until the next sync", message.ID)
				}
			}
			if !found {
				return fmt.Errorf("delete message %d: %w", message.ID, ErrMessageElsewhere)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gone, nil
}
