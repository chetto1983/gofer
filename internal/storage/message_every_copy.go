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
	SharedMailbox string // the shared mailbox the folder is in, if any
}

// MessageCopiesForUser lists every copy of one of the user's messages, none
// for a message that is not theirs. A copy in a shared mailbox the user turned
// off is left out, as everywhere else.
func (db *DB) MessageCopiesForUser(ctx context.Context, messageID int64, userID string) ([]MessageCopy, error) {
	return messageCopies(ctx, db.Read(), userID, `m.id = ?`, messageID)
}

// ThreadCopiesForUser is MessageCopiesForUser for every message of a
// conversation.
func (db *DB) ThreadCopiesForUser(ctx context.Context, accountID, threadID, userID string) ([]MessageCopy, error) {
	return messageCopies(ctx, db.Read(), userID, `m.account_id = ? AND m.thread_id = ?`, accountID, threadID)
}

func messageCopies(ctx context.Context, q rowsQueryer, userID, where string, args ...any) ([]MessageCopy, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT m.id, m.account_id, f.id, `+effectiveFolderRoleSQL("f")+`, f.shared_mailbox
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		JOIN message_folder_state mfs ON mfs.message_id = m.id
		JOIN folders f ON f.id = mfs.folder_id
		WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0 AND mfs.is_deleted = 0
		  AND `+sharedMailboxOnSQL("f")+` AND `+where+`
		ORDER BY m.id, f.id`, append([]any{strings.TrimSpace(userID)}, args...)...)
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

// DeleteEveryCopyAndQueueForUser deletes messages for good from every folder
// that shows them, all of them or none, and returns the copies deleted. A
// message without a copy left is ErrMessageElsewhere.
func (db *DB) DeleteEveryCopyAndQueueForUser(ctx context.Context, messageIDs []int64, userID string) ([]MessageCopy, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, fmt.Errorf("message owner is required")
	}
	var gone []MessageCopy
	err := db.permanentlyDeleteAndQueue(ctx, func(tx *sql.Tx, deleted *permanentDeletes) error {
		for _, messageID := range uniquePositiveInt64s(messageIDs) {
			copies, err := messageCopies(ctx, tx, userID, `m.id = ?`, messageID)
			if err != nil {
				return err
			}
			if len(copies) == 0 {
				return fmt.Errorf("delete message %d: %w", messageID, ErrMessageElsewhere)
			}
			for _, c := range copies {
				// Gmail's labels are folders of one copy, which the first
				// delete took from all of them.
				left, err := messageCopies(ctx, tx, userID, `m.id = ?`, messageID)
				if err != nil {
					return err
				}
				if !slices.Contains(left, c) {
					continue
				}
				if err := permanentlyDeleteMessagesTx(ctx, tx, []int64{messageID}, c.FolderID, userID, deleted); err != nil {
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
