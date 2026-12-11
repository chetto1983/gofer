package storage

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// attachGmailMailAccess marks the Gmail accounts a change of which Google
// refused for want of mail access and can still be retried. It is read from
// the queue each time, so it ends with the change that raised it.
func (db *DB) attachGmailMailAccess(ctx context.Context, userID string, accounts []models.Account) error {
	rows, err := db.Read().QueryContext(ctx, `SELECT DISTINCT mm.account_id FROM message_mutations mm
		JOIN accounts a ON a.id = mm.account_id
		WHERE a.user_id = ? AND a.provider = 'gmail' AND mm.status = ? AND (mm.next_attempt_at IS NULL OR mm.next_attempt_at != ?) AND substr(mm.last_error, 1, ?) = ?`,
		userID, MessageMutationFailed, parkedRetryAt, len(models.GmailMailAccessError), models.GmailMailAccessError)
	if err != nil {
		return err
	}
	defer rows.Close()
	waiting := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		waiting[id] = true
	}
	for i := range accounts {
		accounts[i].NeedsMailAccess = waiting[accounts[i].ID]
	}
	return rows.Err()
}
