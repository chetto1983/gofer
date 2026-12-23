package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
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

// forkRepairVersion is upstream's last schema version whose number this fork
// had used for a change of its own. The fork takes no numbers any more
// (CONTRIBUTING.md, "Schema versions in the aura fork"), so upstream's next
// one can't meet a database that already says it.
const forkRepairVersion = 172

// forkRepairTables and forkRepairColumns are what upstream's migrations add
// that a database of this fork may lack at forkRepairVersion, as an earlier
// build had marked their number. repairForkSchema adds them.
var forkRepairTables = []string{
	"account_catch_all_domains", "account_stale_uidnext", "service_accounts", "api_tokens",
	"kept_content_failures", "opened_messages", "mail_rule_age_checks",
}

var forkRepairColumns = map[string][]string{
	"message_mutations":    mailActionColumns,
	"label_mutation_queue": mailActionColumns,
	"mcp_tokens":           {"hint", "auth_version"},
	"mcp_oauth_codes":      {"auth_version"},
	"mcp_oauth_grants":     {"auth_version"},
	"accounts":             {"keep_content", "keep_opened"},
	"folders":              {"keep_content"},
}

// repairForkSchema brings a database of this fork's earlier builds to
// upstream's forkRepairVersion. It marks no version and changes nothing in a
// database that lacks nothing, or that is at any other version. It repairs
// what those builds' numbers skipped:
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
//   - This repair was 166 here, then 167, 168, 171 and 172. A database marked
//     with one of them skipped upstream's: the accounts whose servers report
//     a stale UIDNEXT (166, stale_uidnext.go), the catch-all domains chosen
//     for accounts (167, catch_all_domains.go), how much mail is kept on disk
//     and the downloads that failed (168, kept_content.go), how long opened
//     mail stays there and when it was opened (171, kept_content.go), and the
//     daily check of old mail (172, mail_rule_ages.go).
//
// Upstream's later migrations up to forkRepairVersion run first; none of them
// needs what is missing. The mail on disk is dated as opened now only where
// the dates are missing: a database upstream's 171 ran on keeps its own.
func repairForkSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	needed, err := forkRepairNeeded(tx)
	if err != nil || !needed {
		return err
	}
	log.Printf("storage: adding what an earlier build of this fork left out of schema %d", forkRepairVersion)
	if err := repairForkSchemaTx(tx); err != nil {
		return fmt.Errorf("repair the fork's schema: %w", err)
	}
	return tx.Commit()
}

func repairForkSchemaTx(tx *sql.Tx) error {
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
	return nil
}

// forkRepairNeeded reports whether a database at forkRepairVersion lacks
// something repairForkSchema adds. It only reads.
func forkRepairNeeded(db interface {
	QueryRow(string, ...any) *sql.Row
}) (bool, error) {
	var version int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return false, fmt.Errorf("read schema version: %w", err)
	}
	if version != forkRepairVersion {
		return false, nil
	}
	missing := func(query string, args ...any) (bool, error) {
		var found bool
		if err := db.QueryRow(query, args...).Scan(&found); err != nil {
			return false, fmt.Errorf("check the fork's schema: %w", err)
		}
		return !found, nil
	}
	for _, table := range forkRepairTables {
		if needed, err := missing(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = ?)`, table); err != nil || needed {
			return needed, err
		}
	}
	for table, columns := range forkRepairColumns {
		for _, column := range columns {
			if needed, err := missing(`SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name = ?)`, table, column); err != nil || needed {
				return needed, err
			}
		}
	}
	// The activity that takes a daily check (addMailRuleAgeChecksTx).
	return missing(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'mail_rule_runs' AND instr(sql, '''schedule''') > 0)`)
}

// forkRepairNeededAt is forkRepairNeeded for a closed database.
func forkRepairNeededAt(path string) (needed bool, err error) {
	db, err := openReadOnlyDB(path)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return forkRepairNeeded(db)
}

// withForkRepairTables is present with the tables only repairForkSchema adds,
// so the per-user storage migration takes a shared database that still lacks
// them, at any version. The databases it makes have them.
func withForkRepairTables(present map[string]bool) map[string]bool {
	all := maps.Clone(present)
	for _, table := range forkRepairTables {
		all[table] = true
	}
	return all
}

// leaveOutForkGaps takes the columns only repairForkSchema adds out of what
// is copied from a source table that lacks them.
func leaveOutForkGaps(tx *sql.Tx, table *UserStorageMigrationTable) error {
	for _, column := range forkRepairColumns[table.Name] {
		present, err := columnExistsTx(tx, table.Name, column)
		if err != nil {
			return err
		}
		if !present {
			table.Columns = slices.DeleteFunc(table.Columns, func(name string) bool { return name == column })
		}
	}
	return nil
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
