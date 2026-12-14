package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/audit"
)

// ErrInstanceUserAbsent is a subject no user is known by under the issuer.
var ErrInstanceUserAbsent = errors.New("no user for the instance subject")

// PrepareInstanceUserDeletion starts deleting the person a trusted issuer
// knows as subject, for the host of a managed Gofer: on its instance route
// the shared secret is the authority, so there is no administrator, session
// or typed confirmation. In one transition the person is disabled, which
// revokes their sessions, marked as being deleted with their own ID as the
// one who started it, and their mailboxes stop. A person already being
// deleted is resumed, with no second event. Administrators, the setup owner
// and anyone who is not an ordinary webmail user are
// ErrAdministratorUserDeletionTargetInvalid.
func (m *Manager) PrepareInstanceUserDeletion(ctx context.Context, issuer, subject string) (*PrepareAdministratorUserDeletionResult, error) {
	if strings.TrimSpace(issuer) == "" || subject == "" {
		return nil, ErrInstanceUserAbsent
	}
	now := m.clock.Now().UTC()
	result := &PrepareAdministratorUserDeletionResult{}
	owned := m.userStorage.Load()
	err := m.runSecurityTransition(ctx, SecurityTransitionUserDeletion, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT user_id FROM auth_identities WHERE issuer = ? AND subject = ?`, issuer, subject).
			Scan(&result.TargetUserID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInstanceUserAbsent
			}
			return fmt.Errorf("find the instance subject's user: %w", err)
		}
		userID := result.TargetUserID
		var userType UserType
		var isAdmin, deletionPending int
		if err := tx.QueryRowContext(ctx, `SELECT username, user_type, is_admin, deletion_pending FROM users WHERE id = ?`, userID).
			Scan(&result.Username, &userType, &isAdmin, &deletionPending); err != nil {
			return fmt.Errorf("load instance deletion target: %w", err)
		}
		if userType != UserTypeWebmail || isAdmin != 0 {
			return ErrAdministratorUserDeletionTargetInvalid
		}
		if err := refuseSetupOwnerDeletion(ctx, tx, userID); err != nil {
			return err
		}
		result.Resumed = deletionPending == 1
		if !result.Resumed {
			if _, err := m.setUserStatusTx(ctx, tx, userID, UserStatusDisabled, "", now); err != nil {
				return err
			}
			eventID, err := m.markUserDeletionPendingTx(ctx, tx, userDeletionStart{
				targetUserID: userID, username: result.Username, startedBy: userID,
				reason: AuthEventReasonInstanceAction, now: now,
			})
			if err != nil {
				return err
			}
			started := userDeletionStartedAudit(userID, result.Username, eventID)
			started.Actor = audit.Actor{Kind: audit.ActorSystem}
			started.Metadata = map[string]any{"source": string(AuthEventReasonInstanceAction)}
			if err := m.auditChange(ctx, tx, started); err != nil {
				return err
			}
		}
		ids, err := markUserMailboxesDeletingTx(ctx, tx, owned, userID, now)
		result.AccountIDs = ids
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
