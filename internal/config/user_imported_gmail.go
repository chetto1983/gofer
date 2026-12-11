package config

import (
	"context"
	"errors"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// ErrImportedMailboxMismatch is a sign-in to a Google account other than the
// one an imported Gmail account holds the mail of.
var ErrImportedMailboxMismatch = errors.New("the sign-in is not to the imported mailbox")

// ClaimImportedSubject gives an imported Gmail account the id Google names
// its account by, which the import could not learn. placeholder is the id
// the import gave it. Its address stands in for the id, so the sign-in must
// be to the address the account already has. The drafts and sent copies
// waiting on the account move to the new id with it, so they still find it.
func (s *UserAccountStore) ClaimImportedSubject(ctx context.Context, owner, id, placeholder string, req *models.CreateAccountRequest) error {
	subject := strings.TrimSpace(req.ProviderAccountID)
	if placeholder == "" || subject == "" || subject == placeholder {
		return ErrImportedMailboxMismatch
	}
	return s.WithAccountForUser(ctx, owner, id, func(_ *AccountStore, db *storage.DB) error {
		tx, err := db.Write().BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var taken int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE user_id=? AND provider=? AND provider_account_id=? AND id!=?`, owner, req.Provider, subject, id).Scan(&taken); err != nil {
			return err
		} else if taken > 0 {
			return ErrMailboxExists
		}
		result, err := tx.ExecContext(ctx, `UPDATE accounts SET provider_account_id=?,updated_at=CURRENT_TIMESTAMP WHERE id=? AND user_id=? AND provider=? AND auth_method='oauth2' AND provider_account_id=? AND email_address=? COLLATE NOCASE AND COALESCE(is_deleting,0)=0`,
			subject, id, owner, req.Provider, placeholder, strings.TrimSpace(req.EmailAddress))
		if err != nil {
			return err
		}
		if claimed, err := result.RowsAffected(); err != nil {
			return err
		} else if claimed != 1 {
			return ErrImportedMailboxMismatch
		}
		for table, query := range map[string]string{
			"gofer_provider_draft_states":  `UPDATE gofer_provider_draft_states SET mailbox_subject=? WHERE mailbox_subject=? AND account_id=?`,
			"gofer_provider_send_receipts": `UPDATE gofer_provider_send_receipts SET mailbox_subject=? WHERE mailbox_subject=? AND send_id IN (SELECT id FROM outgoing_sends WHERE account_id=?)`,
		} {
			// Only stores that deliver mail per user have these tables.
			var present int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&present); err != nil {
				return err
			}
			if present == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, query, subject, placeholder, id); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
}
