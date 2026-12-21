package mailauth

import (
	"context"
	"database/sql"
	"fmt"
)

// The import ledger keyed each account an instance import created or adopted
// by the importer's own id for it. The import route is gone; the table is
// left in place, unread, so existing installs keep working unchanged. A
// later migration can drop it.
const instanceImportSchema = `
		CREATE TABLE IF NOT EXISTS instance_imports (
			subject TEXT NOT NULL CHECK(subject<>''),
			source_id TEXT NOT NULL CHECK(source_id<>''),
			account_id TEXT NOT NULL CHECK(account_id<>''),
			imported_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY(subject, source_id)
		);`

// instanceRemovedSubjectSchema keeps the subjects the host removed, so a
// later token for one never makes the person again.
const instanceRemovedSubjectSchema = `
		CREATE TABLE IF NOT EXISTS instance_removed_subjects (
			subject TEXT PRIMARY KEY CHECK(subject<>''),
			removed_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

// MarkSubjectRemoved records that the host removed subject. Marking it
// again changes nothing.
func (s *UserCredentials) MarkSubjectRemoved(ctx context.Context, subject string) error {
	if _, err := s.routing.System().Write().ExecContext(ctx, `INSERT INTO instance_removed_subjects(subject) VALUES(?) ON CONFLICT(subject) DO NOTHING`, subject); err != nil {
		return fmt.Errorf("record the removed subject: %w", err)
	}
	return nil
}

// SubjectRemoved reports whether the host removed subject.
func (s *UserCredentials) SubjectRemoved(ctx context.Context, subject string) (bool, error) {
	return subjectRemoved(ctx, s.routing.System().Read(), subject)
}

// SubjectRemovedTx is SubjectRemoved inside tx, a transaction on the system
// database (auth.RemovedSubjects).
func (s *UserCredentials) SubjectRemovedTx(ctx context.Context, tx *sql.Tx, subject string) (bool, error) {
	return subjectRemoved(ctx, tx, subject)
}

func subjectRemoved(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, subject string) (bool, error) {
	var removed bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_removed_subjects WHERE subject=?)`, subject).Scan(&removed); err != nil {
		return false, fmt.Errorf("read the removed subjects: %w", err)
	}
	return removed, nil
}
