package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// sharedMailboxTablesSQL holds what shared mailboxes need besides the two
// folder columns: the shared mailboxes each account can open, and the sender
// identities Gofer made for them. schema.sql has the same.
const sharedMailboxTablesSQL = `
CREATE TABLE IF NOT EXISTS shared_mailboxes (
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	email TEXT NOT NULL CHECK (email != ''),
	state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'removed')),
	enabled INTEGER NOT NULL DEFAULT 1,
	server_name TEXT NOT NULL DEFAULT '',
	custom_name TEXT NOT NULL DEFAULT '',
	discovered_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	last_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	removed_at DATETIME,
	PRIMARY KEY (account_id, email)
);
CREATE TABLE IF NOT EXISTS shared_mailbox_identities (
	identity_id TEXT PRIMARY KEY,
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	mailbox_email TEXT NOT NULL CHECK (mailbox_email != ''),
	generated_name TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'inactive', 'disabled', 'deleted')),
	sender_check TEXT NOT NULL DEFAULT '' CHECK (sender_check IN ('', 'accepted', 'rejected', 'unknown')),
	sender_check_message TEXT NOT NULL DEFAULT '',
	sender_checked_at DATETIME,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	UNIQUE (account_id, mailbox_email)
);`

// ensurePolicyTables adds upstream's policy tables (policy_migration.go)
// where they are missing, without marking a version. The builds of this
// fork that marked shared mailboxes 156 left a database at 156 without
// them, so upstream's 156 skips it, while its 157, 160 and 161 still run
// and move the allowed mail lists, the server exceptions and who the
// proxies are for into them. 157 is the first of those, so this runs before
// it.
func ensurePolicyTables(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(policyTablesSQL); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateV162ToV163 adds shared mailboxes: the shared mailbox a folder is in
// and its role there, and the shared_mailboxes and shared_mailbox_identities
// tables. Both tables start empty; the next folder sync fills them.
//
// Earlier builds of this fork numbered shared mailboxes 151, 156, then 162,
// all numbers upstream Gofer later took. A database those builds made
// skipped upstream's migration of that number, so this one adds what those
// migrations add where it is missing: the action columns of the mail queues
// (151, mail_actions.go) and the service accounts and their API tokens
// (162, service_accounts.go). The shared mailbox objects already there are
// kept.
//
// The repair of a fork-156 database is ensurePolicyTables, which runs before
// upstream's 157 so that 157, 160 and 161 find the policy tables. This one
// also creates the policy tables and moves the allowed mail lists (157,
// once) only as the existence checks the fork's migrations repair by
// (CONTRIBUTING.md): on a database that reached 161 both find their work
// done and change nothing. Moving the repair here would run 157 to 161 on a
// fork-156 database without the tables.
//
// Upstream's 159 to 161 need nothing from it: 159 makes the administrator
// roles from the users table alone, and 160 and 161 find the policy tables
// that ensurePolicyTables made before 157. Their moves are recorded only
// when something moved, and Open runs them again each time
// (moveCopiedServerExceptions, moveCopiedProxyAccess), so nothing is left
// for this one to redo. Upstream's 162 only creates two empty tables.
func migrateV162ToV163(db *sql.DB) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 163 {
		return nil
	}
	if err := addMailActionColumnsTx(tx); err != nil {
		return fmt.Errorf("add mail action columns: %w", err)
	}
	if _, err := tx.Exec(serviceAccountTablesSQL); err != nil {
		return fmt.Errorf("create the service accounts: %w", err)
	}
	if _, err := tx.Exec(policyTablesSQL); err != nil {
		return fmt.Errorf("create policy tables: %w", err)
	}
	if err := moveMailListsOnce(ctx, tx, time.Now().UTC()); err != nil {
		return err
	}
	// An older database being upgraded in parts may have no folders yet.
	folders, err := tableExistsTx(tx, "folders")
	if err != nil {
		return fmt.Errorf("check folders: %w", err)
	}
	for _, column := range []string{"shared_mailbox", "shared_role"} {
		if !folders {
			break
		}
		exists, err := columnExistsTx(tx, "folders", column)
		if err != nil {
			return fmt.Errorf("check folders.%s: %w", column, err)
		}
		if exists {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE folders ADD COLUMN ` + column + ` TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add folders.%s: %w", column, err)
		}
	}
	// Some old test databases hold a folders table without accounts.
	indexable := false
	if folders {
		if indexable, err = columnExistsTx(tx, "folders", "account_id"); err != nil {
			return fmt.Errorf("check folders.account_id: %w", err)
		}
	}
	if indexable {
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_folders_shared_mailbox
			ON folders(account_id, shared_mailbox, shared_role) WHERE shared_mailbox != ''`); err != nil {
			return fmt.Errorf("index folders by shared mailbox: %w", err)
		}
	}
	if _, err := tx.Exec(sharedMailboxTablesSQL); err != nil {
		return fmt.Errorf("create shared mailbox tables: %w", err)
	}
	if err := markSchemaVersion(tx, 163); err != nil {
		return err
	}
	return tx.Commit()
}
