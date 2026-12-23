package storage

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
)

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

// migrateV172ToV173 brings the databases of this fork's earlier builds to
// upstream's schema 172. It changes nothing in a database that only
// upstream's migrations made. It repairs what those builds' numbers skipped,
// by what is there and not by the version (CONTRIBUTING.md, "Schema versions
// in the aura fork"):
//
//   - Shared mailboxes were 151 here, then 156, 162 and 163. Upstream's 163
//     makes the same tables, but a database marked 151 skipped the action
//     columns of the mail queues (mail_actions.go), and one marked 162 the
//     service accounts and their API tokens (service_accounts.go). A
//     database marked 156 gets the policy tables before 157
//     (ensurePolicyTables).
//   - The MCP tables were made at every start, outside the schema's numbers,
//     without the columns upstream's 164 has. That one finds the tables
//     there and leaves them as they are.
//   - This repair was 166 here until upstream's 166 made the accounts whose
//     servers report a stale UIDNEXT (stale_uidnext.go). A database marked
//     166 by this fork skipped that table, so it is made here where missing.
//   - It was 167 here until upstream's 167 made the catch-all domains chosen
//     for accounts (catch_all_domains.go). A database marked 167 by this fork
//     skipped that table, so it is made here where missing.
//   - It was 168 here until upstream's 168 added how much of each account's
//     and folder's mail is kept on disk, and the downloads that failed
//     (kept_content.go). A database marked 168 by this fork skipped those
//     columns and that table, so they are added here where missing.
//     Upstream's 169 and 170 still run first; they need only the accounts
//     and messages tables, so nothing of 168 has to come before them.
//   - It was 171 here until upstream's 171 added how long opened mail stays
//     on disk and when it was last opened (kept_content.go). A database
//     marked 171 by this fork skipped them, so they are added here where the
//     dates are missing, and only then is the mail on disk dated: a database
//     upstream's 171 ran on keeps the dates it has. Upstream's 172 still
//     runs first; it needs only the accounts and the rules' activity.
//   - It was 172 here until upstream's 172 added the daily check of old mail
//     (mail_rule_ages.go). A database marked 172 by this fork skipped when
//     each account was last checked and an activity that takes a check, so
//     they are added here where missing.
func migrateV172ToV173(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 173 {
		return nil
	}
	if _, err := tx.Exec(accountCatchAllDomainsTableSQL); err != nil {
		return fmt.Errorf("create the catch-all domains: %w", err)
	}
	if _, err := tx.Exec(accountStaleUIDNextTableSQL); err != nil {
		return fmt.Errorf("create the accounts with a stale UIDNEXT: %w", err)
	}
	if err := addMailActionColumnsTx(tx); err != nil {
		return fmt.Errorf("add mail action columns: %w", err)
	}
	if _, err := tx.Exec(serviceAccountTablesSQL); err != nil {
		return fmt.Errorf("create the service accounts: %w", err)
	}
	if err := rebuildForkMCPTablesTx(tx); err != nil {
		return err
	}
	if err := addKeepContentTx(tx); err != nil {
		return fmt.Errorf("add how much mail is kept on disk: %w", err)
	}
	opened, err := tableExistsTx(tx, "opened_messages")
	if err != nil {
		return err
	}
	if !opened {
		if err := addKeepOpenedTx(tx); err != nil {
			return fmt.Errorf("add how long opened mail stays on disk: %w", err)
		}
	}
	if err := addMailRuleAgeChecksTx(tx); err != nil {
		return fmt.Errorf("add the daily check of old mail: %w", err)
	}
	if err := markSchemaVersion(tx, 173); err != nil {
		return err
	}
	return tx.Commit()
}

// forkMCPTables are the MCP tables this fork's earlier builds made without
// auth_version, with the columns they had.
var forkMCPTables = []struct{ name, columns string }{
	{"mcp_tokens", "id,user_id,name,token_hash,scopes,kind,client_id,grant_id,mailboxes,created_at,expires_at,last_used_at,revoked_at"},
	{"mcp_oauth_codes", "code_hash,client_id,user_id,redirect_uri,scopes,code_challenge,resource,expires_at,used_at,grant_id,mailboxes"},
	{"mcp_oauth_grants", "id,client_id,user_id,scopes,mailboxes,refresh_hash,refresh_expires_at,created_at,last_used_at,revoked_at"},
}

// forkMCPTable reports whether name is one of forkMCPTables.
func forkMCPTable(name string) bool {
	return slices.ContainsFunc(forkMCPTables, func(table struct{ name, columns string }) bool { return table.name == name })
}

// rebuildForkMCPTablesTx gives the MCP tables of this fork's earlier builds
// the shape of upstream's. They are made again, not altered, as auth_version
// has no default and SQLite adds no such column to a table. Every row is
// kept. A token, code or grant takes its user's present auth_version, so it
// still works, and ends with the next password change as a new one does. A
// token's hint stays empty: its last characters are not known from its hash.
//
// Dropping mcp_oauth_grants deletes the spent refresh tokens that point at
// it. Upstream's 164 has just made that table, so it is empty.
func rebuildForkMCPTablesTx(tx *sql.Tx) error {
	for _, table := range forkMCPTables {
		exists, err := tableExistsTx(tx, table.name)
		if err != nil {
			return err
		}
		current, err := columnExistsTx(tx, table.name, "auth_version")
		if err != nil {
			return err
		}
		if !exists || current {
			continue
		}
		old := table.name + "_before_166"
		for _, statement := range []string{
			`CREATE TABLE ` + old + ` AS SELECT * FROM ` + table.name,
			`DROP TABLE ` + table.name,
			mcpTablesSQL,
			`INSERT INTO ` + table.name + ` (` + table.columns + `,auth_version)
				SELECT ` + table.columns + `,(SELECT u.auth_version FROM users u WHERE u.id=old.user_id) FROM ` + old + ` old`,
			`DROP TABLE ` + old,
		} {
			if _, err := tx.Exec(statement); err != nil {
				line, _, _ := strings.Cut(strings.TrimSpace(statement), "\n")
				return fmt.Errorf("rebuild %s: %s: %w", table.name, line, err)
			}
		}
	}
	return nil
}
