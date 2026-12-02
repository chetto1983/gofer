package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// ErrExternalSubject is a subject from a trusted issuer that is not a
// UUID in its canonical form, the only form Gofer turns into a user.
var ErrExternalSubject = errors.New("the issuer's subject is not a canonical UUID")

// EnsureExternalUser returns the Gofer user a trusted token issuer knows as
// subject, creating it on first sight: a webmail user, never an
// administrator, whose ID is the subject and whose username is the subject
// without its dashes. The issuer and subject are kept as the user's sign-in
// identity, so the same pair always finds the same user.
//
// A subject that is not a canonical lowercase UUID is ErrExternalSubject. A
// user that is disabled, pending, being deleted, or no longer a webmail user
// is ErrUserNotActive, and no other user is created in its place. Calls for
// the same new subject at once create one user.
func (m *Manager) EnsureExternalUser(ctx context.Context, issuer, subject string) (*User, error) {
	if parsed, err := uuid.Parse(subject); err != nil || parsed.String() != subject {
		return nil, ErrExternalSubject
	}
	if strings.TrimSpace(issuer) == "" {
		return nil, errors.New("an external user needs its issuer")
	}
	// Every MCP request comes here, so a known user is read without taking
	// the write lock.
	user, err := externalUser(ctx, m.db.Read(), issuer, subject)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return user, err
	}
	err = m.runSecurityTransition(ctx, SecurityTransitionIdentityChange, func(tx *sql.Tx) error {
		user, err = externalUser(ctx, tx, issuer, subject)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := m.clock.Now().UTC()
		username := strings.ReplaceAll(subject, "-", "")
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO users (id, username, username_normalized, status, user_type, is_admin, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
			subject, username, username, UserStatusActive, UserTypeWebmail, now, now,
		); err != nil {
			return fmt.Errorf("insert external user: %w", err)
		}
		identityID, err := m.tokens.ID()
		if err != nil {
			return fmt.Errorf("generate identity ID: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_identities (id, user_id, provider, issuer, subject, created_at, linked_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(issuer, subject) DO NOTHING`,
			identityID, subject, oidcIdentityProvider, issuer, subject, now, now,
		); err != nil {
			return fmt.Errorf("insert external identity: %w", err)
		}
		user, err = externalUser(ctx, tx, issuer, subject)
		return err
	})
	if err != nil {
		return nil, err
	}
	return user, nil
}

type externalUserQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// externalUser reads the user behind an issuer's subject: sql.ErrNoRows when
// there is none yet, ErrUserNotActive when it may not act.
func externalUser(ctx context.Context, q externalUserQueryer, issuer, subject string) (*User, error) {
	var userID string
	var deletionPending int
	if err := q.QueryRowContext(ctx, `
		SELECT u.id, u.deletion_pending FROM auth_identities i JOIN users u ON u.id = i.user_id
		WHERE i.issuer = ? AND i.subject = ?`, issuer, subject,
	).Scan(&userID, &deletionPending); err != nil {
		return nil, err
	}
	user, err := scanUser(q.QueryRowContext(ctx, userSelect+` WHERE id = ?`, userID))
	if err != nil {
		return nil, fmt.Errorf("read external user: %w", err)
	}
	if !user.Status.AllowsAuthentication() || deletionPending != 0 || user.UserType != UserTypeWebmail || user.IsAdmin {
		return nil, ErrUserNotActive
	}
	return user, nil
}
