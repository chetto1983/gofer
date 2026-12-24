package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// DraftWaitingToSendError refuses to save over a draft whose send, SendID,
// is waiting or being sent.
type DraftWaitingToSendError struct{ SendID string }

func (e DraftWaitingToSendError) Error() string {
	return "the draft is waiting to be sent (send " + e.SendID + ")"
}

// refuseWaitingSendTx fails with DraftWaitingToSendError when draft asks to
// refuse a waiting send and its message has one. It runs in the transaction
// that saves the draft, on the store's one write connection, so no send can
// be queued between the check and the save.
func refuseWaitingSendTx(ctx context.Context, tx *sql.Tx, draft DraftMessageInput) error {
	if !draft.RefuseWaitingSend {
		return nil
	}
	var sendID string
	err := tx.QueryRowContext(ctx, `SELECT o.id FROM outgoing_sends o JOIN messages m ON m.id = o.message_id
		WHERE m.account_id = ? AND m.internet_message_id = ? AND o.status IN (?, ?) LIMIT 1`,
		draft.AccountID, draft.InternetMessageID, OutgoingSendPending, OutgoingSendSending).Scan(&sendID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the draft's sending: %w", err)
	}
	return DraftWaitingToSendError{SendID: sendID}
}

// MessageSendUnderWay is the status of the message's send, waiting or sending,
// or "" when it has neither. That send goes out wherever the message is moved.
func (db *DB) MessageSendUnderWay(ctx context.Context, messageID int64) (string, error) {
	var status string
	err := db.Read().QueryRowContext(ctx, `SELECT status FROM outgoing_sends WHERE message_id = ? AND status IN (?, ?)`,
		messageID, OutgoingSendPending, OutgoingSendSending).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("check the message's sending: %w", err)
	}
	return status, nil
}

// IsTrashFolder reports whether the folder is a Trash, the account's or a
// shared mailbox's.
func (db *DB) IsTrashFolder(ctx context.Context, folderID string) (bool, error) {
	var trash bool
	err := db.Read().QueryRowContext(ctx, `SELECT `+effectiveFolderRoleSQL("f")+` = 'trash' FROM folders f WHERE f.id = ?`, folderID).Scan(&trash)
	if err != nil {
		return false, fmt.Errorf("check the folder's role: %w", err)
	}
	return trash, nil
}
