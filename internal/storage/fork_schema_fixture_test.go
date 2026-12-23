package storage

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// withoutAgeChecks drops when each account's old mail was last checked, which
// upstream's 172 adds. The rules' activity keeps the shape 172 gives it.
const withoutAgeChecks = `DROP TABLE mail_rule_age_checks`

// withoutKeepOpened drops what upstream's 171 adds and leaves its 172, as a
// database the fork marked 171 has it once that one ran.
const withoutKeepOpened = `DROP TABLE opened_messages; ALTER TABLE accounts DROP COLUMN keep_opened`

// withoutOpenedDates drops what upstream's 171 and 172 add.
const withoutOpenedDates = withoutAgeChecks + `; ` + withoutKeepOpened

// withoutKeptContent drops what upstream's 168 to 172 add: how much mail is
// kept on disk, the downloads that failed, the mail downloaded ahead and the
// folder choices waiting for their folders.
const withoutKeptContent = withoutOpenedDates + `; DROP TABLE folder_keep_content_presets; DROP TABLE kept_ahead_messages; DROP TABLE kept_content_failures; ALTER TABLE accounts DROP COLUMN keep_content; ALTER TABLE folders DROP COLUMN keep_content`

// withoutKeepContent168 drops what upstream's 168, 171 and 172 add and leaves its
// 169 and 170, as a database the fork marked 168 has them once those two ran.
const withoutKeepContent168 = withoutOpenedDates + `; DROP TABLE kept_content_failures; ALTER TABLE accounts DROP COLUMN keep_content; ALTER TABLE folders DROP COLUMN keep_content`

// withoutCatchAllDomains drops what upstream's 167 adds.
const withoutCatchAllDomains = `DROP TABLE account_catch_all_domains`

// withoutStaleUIDNext drops what upstream's 166 adds.
const withoutStaleUIDNext = `DROP TABLE account_stale_uidnext`

// withoutFlagColors drops what upstream's 165 adds.
const withoutFlagColors = `ALTER TABLE message_mutations DROP COLUMN target_flag_color; ALTER TABLE message_mutations DROP COLUMN target_flag_copy`

// withoutMCPTables drops what upstream's 164 adds.
const withoutMCPTables = `DROP TABLE mcp_tokens; DROP TABLE mcp_oauth_codes; DROP TABLE mcp_oauth_spent_refresh; DROP TABLE mcp_oauth_grants; DROP TABLE mcp_oauth_clients`

// forkMCPTablesSQL makes the MCP tables as every build of this fork from
// v0.25.0-aura.1 to .14 made them at each start, whatever the schema's
// version: without auth_version, hint and the spent refresh tokens.
const forkMCPTablesSQL = `
CREATE TABLE IF NOT EXISTS mcp_tokens (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL DEFAULT '',
	token_hash TEXT NOT NULL UNIQUE,
	scopes TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT 'personal' CHECK (kind IN ('personal', 'oauth')),
	client_id TEXT NOT NULL DEFAULT '',
	-- The OAuth grant an access token was issued under (mcp_oauth.go).
	grant_id TEXT NOT NULL DEFAULT '',
	-- The mailboxes the token may reach, one key a line; '' for all.
	mailboxes TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	expires_at DATETIME,
	last_used_at DATETIME,
	revoked_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_mcp_tokens_user ON mcp_tokens(user_id, created_at);
CREATE TABLE IF NOT EXISTS mcp_oauth_clients (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL DEFAULT '',
	redirect_uris TEXT NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS mcp_oauth_codes (
	code_hash TEXT PRIMARY KEY,
	client_id TEXT NOT NULL REFERENCES mcp_oauth_clients(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	redirect_uri TEXT NOT NULL,
	scopes TEXT NOT NULL DEFAULT '',
	code_challenge TEXT NOT NULL,
	resource TEXT NOT NULL DEFAULT '',
	expires_at DATETIME NOT NULL,
	used_at DATETIME,
	-- The grant the code was traded for, revoked if it comes again.
	grant_id TEXT NOT NULL DEFAULT '',
	mailboxes TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS mcp_oauth_grants (
	id TEXT PRIMARY KEY,
	client_id TEXT NOT NULL REFERENCES mcp_oauth_clients(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	scopes TEXT NOT NULL DEFAULT '',
	-- The mailboxes the user let it reach, one key a line; '' for all.
	mailboxes TEXT NOT NULL DEFAULT '',
	refresh_hash TEXT NOT NULL UNIQUE,
	refresh_expires_at DATETIME NOT NULL,
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	last_used_at DATETIME,
	revoked_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_mcp_oauth_grants_user ON mcp_oauth_grants(user_id, created_at)`

// markSchema leaves version as the only one a database records.
func markSchema(version int) string {
	return fmt.Sprintf(`DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (%d)`, version)
}

// repairAgain runs the repair on a database that needs none, where every step
// must find its work done.
func repairAgain(t *testing.T, db *DB) {
	t.Helper()
	tx, err := db.Write().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if needed, err := forkRepairNeeded(tx); err != nil || needed {
		t.Fatalf("the repair is still needed: %v, %v", needed, err)
	}
	if err := repairForkSchemaTx(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// asForkSchema172 gives a current database the shape v0.28.0-aura.6 left:
// upstream's 171, with the fork's repairs, marked 172.
const asForkSchema172 = withoutAgeChecks + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (172)`

// asForkSchema171 gives a current database the shape v0.28.0-aura.1 to .5
// left: upstream's 170, with the fork's repairs, marked 171.
const asForkSchema171 = withoutOpenedDates + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (171)`

// asForkSchema168 gives a current database the shape v0.27.0-aura.13 left:
// upstream's 167, with the fork's repairs, marked 168.
const asForkSchema168 = withoutKeptContent + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (168)`

// asForkSchema167 gives a current database the shape v0.27.0-aura.11 and .12
// left: upstream's 166, with the fork's repairs, marked 167.
const asForkSchema167 = withoutKeptContent + `; ` + withoutCatchAllDomains + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (167)`

// asForkSchema166 gives a current database the shape v0.27.0-aura.1 to .10
// left: upstream's 165, with the fork's repairs, marked 166.
const asForkSchema166 = withoutKeptContent + `; ` + withoutCatchAllDomains + `; ` + withoutStaleUIDNext + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (166)`

// asForkSchema163 gives a current database the shape v0.25.0-aura.7 to .14
// left: upstream's 162 with the shared mailboxes, marked 163, and the fork's
// own MCP tables.
const asForkSchema163 = withoutFlagColors + `; ` + withoutMCPTables + `; ` + forkMCPTablesSQL + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (163)`

// asForkSchema162 gives a current database the shape v0.25.0-aura.5 and .6
// left: the fork's 163 without upstream's service accounts, marked 162.
const asForkSchema162 = asForkSchema163 + `; DROP TABLE api_tokens; DROP TABLE service_accounts; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (162)`

// withoutSharedMailboxes drops what upstream's 163 adds: the shared mailbox
// columns, tables and index.
const withoutSharedMailboxes = `DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; ALTER TABLE folders DROP COLUMN shared_mailbox; ALTER TABLE folders DROP COLUMN shared_role`

// withoutAdminRoles drops what upstream's 159 adds.
const withoutAdminRoles = `DROP TABLE admin_role_scope_groups; DROP TABLE admin_role_assignments`

// withoutUpstream156To161 drops what upstream's 156 to 161 add: the policy
// tables, the health snapshots and the administrator roles. 160 and 161
// only move rows into the policy tables.
const withoutUpstream156To161 = withoutAdminRoles + `; DROP TABLE policy_values; DROP TABLE policy_assignments; DROP TABLE policies; DROP TABLE user_health`

// asForkSchema151 gives a current database the shape this fork's earlier
// builds left: upstream's schema 150 with the shared mailboxes, marked 151,
// without upstream's 151 action columns and its 152 to 161 additions.
const asForkSchema151 = asForkSchema162 + `; ` + withoutUpstream156To161 + `; ALTER TABLE calendar_sources DROP COLUMN chosen_color;
DROP TABLE message_provider_keywords; DROP TABLE retired_keyword_labels;
ALTER TABLE folders DROP COLUMN mailbox_attributes; ALTER TABLE folders DROP COLUMN flags_metadata_synced;
ALTER TABLE message_folder_state DROP COLUMN remote_keywords;
DROP TABLE mail_rule_tags;
DROP INDEX idx_message_mutations_action; DROP INDEX idx_label_mutation_queue_action;
ALTER TABLE message_mutations DROP COLUMN action_id; ALTER TABLE message_mutations DROP COLUMN action_kind;
ALTER TABLE message_mutations DROP COLUMN action_source; ALTER TABLE message_mutations DROP COLUMN action_rule_id;
ALTER TABLE label_mutation_queue DROP COLUMN action_id; ALTER TABLE label_mutation_queue DROP COLUMN action_kind;
ALTER TABLE label_mutation_queue DROP COLUMN action_source; ALTER TABLE label_mutation_queue DROP COLUMN action_rule_id;
DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (151)`

// asForkSchema156 gives a current database the shape v0.25.0-aura.4 left:
// upstream's 155 with the shared mailboxes, marked 156, without upstream's
// 156 to 161.
const asForkSchema156 = asForkSchema162 + `; ` + withoutUpstream156To161 + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (156)`

// forkSchema156Settings are the administrator's settings a database
// v0.25.0-aura.4 left holds, in the tables upstream's 157, 160 and 161 move
// into policies: allowed mail lists with bob exempt, server exceptions of
// the kinds Aura's lab installation approves (a mail server and a calendar
// server on private addresses, without encryption), and two proxies, one
// for everyone and the default, and one chosen for bob. root is an
// administrator, whom upstream's 159 makes a super administrator.
var forkSchema156Settings = []string{
	`INSERT INTO users (id, username, username_normalized, name) VALUES ('bob', 'bob', 'bob', 'Bob')`,
	`INSERT INTO users (id, username, username_normalized, name, user_type, is_admin) VALUES ('root', 'root', 'root', 'Root', 'management', 1)`,
	`INSERT INTO mail_allowlist_entries (id, kind, value) VALUES ('e1', 'server', 'imap.example.com'), ('e2', 'domain', 'example.com'), ('e3', 'provider', 'gmail')`,
	`INSERT INTO mail_allowlist_exempt_users (user_id) VALUES ('bob')`,
	`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES
		('x1', 'private_target', 'imap', 'mail-test', 3143),
		('x2', 'private_target', 'smtp', 'mail-test', 3025),
		('x3', 'plaintext_transport', 'imap', 'mail-test', 3143),
		('x4', 'plaintext_transport', 'smtp', 'mail-test', 3025),
		('x5', 'private_target', 'http', 'calendar-test', 5232),
		('x6', 'plaintext_transport', 'http', 'calendar-test', 5232)`,
	`INSERT INTO outbound_proxies (id, name, type, host, port, everyone, is_default) VALUES ('office', 'Office', 'http', 'office.example.test', 3128, 1, 1)`,
	`INSERT INTO outbound_proxies (id, name, type, host, port, everyone) VALUES ('lab', 'Lab', 'socks5', 'lab.example.test', 1080, 0)`,
	`INSERT INTO outbound_proxy_users (proxy_id, user_id) VALUES ('lab', 'bob')`,
}

// forkDatabase writes a database as one of this fork's earlier builds made
// it, from that build's schema.sql (testdata) and the MCP tables it made at
// its start, with a shared mailbox, one of its folders, queued changes and an
// AI client's access, and returns its path. The schema 156 one also holds
// forkSchema156Settings.
func forkDatabase(t *testing.T, schemaFile string) string {
	t.Helper()
	schema, err := os.ReadFile(filepath.Join("testdata", schemaFile))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "gofer.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	statements := []string{
		string(schema),
		forkMCPTablesSQL,
		`INSERT INTO users (id, username, username_normalized, name, auth_version) VALUES ('default', 'default', 'default', 'Default', 3)`,
	}
	statements = append(statements, forkData("default")...)
	if schemaFile == "schema_fork_v166.sql" || schemaFile == "schema_fork_v167.sql" || schemaFile == "schema_fork_v168.sql" || schemaFile == "schema_fork_v171.sql" || schemaFile == "schema_fork_v172.sql" {
		// The fork's 166 to 172 gave the MCP rows their user's auth_version.
		statements = append(statements, withAuthVersion(forkMCPData("default"), 3)...)
	} else {
		statements = append(statements, forkMCPData("default")...)
	}
	if schemaFile == "schema_fork_v156.sql" {
		statements = append(statements, forkSchema156Settings...)
	}
	execFixture(t, raw, statements)
	return path
}

// forkData is the mail every fork fixture holds for owner: an account with a
// shared mailbox, one of its folders and queued changes.
func forkData(owner string) []string {
	return []string{
		`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('a1', '` + owner + `', 'imap', 'alex@example.com')`,
		`INSERT INTO folders (id, account_id, name, role) VALUES ('own', 'a1', 'INBOX', 'inbox')`,
		`INSERT INTO folders (id, account_id, name, role, shared_mailbox, shared_role) VALUES ('team', 'a1', 'Inbox', 'custom', 'team@example.com', 'inbox')`,
		`INSERT INTO shared_mailboxes (account_id, email, custom_name) VALUES ('a1', 'team@example.com', 'Team')`,
		`INSERT INTO messages (id, account_id, internet_message_id, subject) VALUES (1, 'a1', '<lunch@example.com>', 'Lunch on Friday?')`,
		`INSERT INTO message_mutations (id, account_id, message_id, folder_id, provider_type, kind, target_value) VALUES ('queued', 'a1', 1, 'own', 'imap', 'read', 1)`,
		`INSERT INTO label_mutation_queue (account_id, message_id, folder_id, provider_type, operation, label_name) VALUES ('a1', 1, 'own', 'keyword', 'add', 'Travel')`,
	}
}

// forkMCPData is the AI access the fork fixtures hold for owner: a token made
// in Settings, limited to two mailboxes and used, one revoked, and an app that
// signed in, with its access token and a code not traded yet. Each secret is
// the text its hash is made from.
func forkMCPData(owner string) []string {
	return []string{
		`INSERT INTO mcp_tokens (id, user_id, name, token_hash, scopes, mailboxes, created_at, expires_at, last_used_at) VALUES ('t1', '` + owner + `', 'Laptop', '` + HashMCPToken(MCPTokenPrefix+"laptop-secret") + `', 'mail.read mail.send', 'account:a1' || char(10) || 'shared:a1:team@example.com', '2026-12-01 10:00:00', '2126-12-01 10:00:00', '2026-12-02 10:00:00')`,
		`INSERT INTO mcp_tokens (id, user_id, name, token_hash, revoked_at) VALUES ('t2', '` + owner + `', 'Old', '` + HashMCPToken(MCPTokenPrefix+"old-secret") + `', '2026-12-01 10:00:00')`,
		`INSERT INTO mcp_oauth_clients (id, name, redirect_uris) VALUES ('c1', 'Notes app', 'https://notes.example.com/callback')`,
		`INSERT INTO mcp_oauth_grants (id, client_id, user_id, scopes, refresh_hash, refresh_expires_at) VALUES ('g1', 'c1', '` + owner + `', 'mail.read', '` + HashMCPToken("refresh-secret") + `', '2126-12-01 10:00:00')`,
		`INSERT INTO mcp_tokens (id, user_id, name, token_hash, scopes, kind, client_id, grant_id, expires_at) VALUES ('t3', '` + owner + `', 'Notes app', '` + HashMCPToken(MCPTokenPrefix+"access-secret") + `', 'mail.read', 'oauth', 'c1', 'g1', '2126-12-01 10:00:00')`,
		`INSERT INTO mcp_oauth_codes (code_hash, client_id, user_id, redirect_uri, scopes, code_challenge, expires_at) VALUES ('` + HashMCPToken("code-secret") + `', 'c1', '` + owner + `', 'https://notes.example.com/callback', 'mail.read', 'challenge', '2126-12-01 10:00:00')`,
	}
}

// withAuthVersion gives the MCP rows statements insert the auth_version
// column upstream's 164 added, set to version.
func withAuthVersion(statements []string, version int) []string {
	out := make([]string, len(statements))
	for i, statement := range statements {
		out[i] = statement
		for _, table := range []string{"mcp_tokens", "mcp_oauth_codes", "mcp_oauth_grants"} {
			if columns, values, found := strings.Cut(statement, ") VALUES ("); found && strings.HasPrefix(statement, "INSERT INTO "+table+" (") {
				out[i] = fmt.Sprintf("%s, auth_version) VALUES (%s, %d)", columns, strings.TrimSuffix(values, ")"), version)
			}
		}
	}
	return out
}

// requireForkMCPDataKept checks that forkMCPData still works: each row kept
// with its values, the live token accepted with its scopes and mailboxes, the
// revoked one refused, the app's access token accepted, and its grant live.
// It changes nothing it checks, so it can run again after another start.
func requireForkMCPDataKept(t *testing.T, db *DB, owner string) {
	t.Helper()
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM mcp_tokens`:        3,
		`SELECT COUNT(*) FROM mcp_oauth_clients`: 1,
		`SELECT COUNT(*) FROM mcp_oauth_codes`:   1,
		`SELECT COUNT(*) FROM mcp_oauth_grants`:  1,
		`SELECT COUNT(*) FROM mcp_tokens WHERE id = 't1' AND name = 'Laptop' AND hint = '' AND last_used_at = '2026-12-02 10:00:00' AND created_at = '2026-12-01 10:00:00'`: 1,
		`SELECT COUNT(*) FROM mcp_oauth_grants WHERE refresh_hash = '` + HashMCPToken("refresh-secret") + `' AND revoked_at IS NULL`:                                        1,
		`SELECT COUNT(*) FROM mcp_tokens t JOIN users u ON u.id = t.user_id AND u.auth_version = t.auth_version`:                                                            3,
		`SELECT COUNT(*) FROM mcp_oauth_codes c JOIN users u ON u.id = c.user_id AND u.auth_version = c.auth_version`:                                                       1,
		`SELECT COUNT(*) FROM mcp_oauth_grants g JOIN users u ON u.id = g.user_id AND u.auth_version = g.auth_version`:                                                      1,
	} {
		if n := countRows(t, db, query); n != want {
			t.Fatalf("%s = %d, want %d", query, n, want)
		}
	}
	// Within a minute of the token's last use, which is then not recorded
	// again.
	ctx, now := t.Context(), time.Date(2026, 12, 2, 10, 0, 30, 0, time.UTC)
	token, err := db.VerifyMCPToken(ctx, MCPTokenPrefix+"laptop-secret", now)
	if err != nil || token.UserID != owner || !slices.Equal(token.Scopes, []string{"mail.read", "mail.send"}) || !slices.Equal(token.Mailboxes, []string{"account:a1", "shared:a1:team@example.com"}) {
		t.Fatalf("kept token = %+v, %v", token, err)
	}
	if _, err := db.VerifyMCPToken(ctx, MCPTokenPrefix+"access-secret", now); err != nil {
		t.Fatal("the app's access token stopped working:", err)
	}
	if _, err := db.VerifyMCPToken(ctx, MCPTokenPrefix+"old-secret", now); err == nil {
		t.Fatal("a revoked token works again")
	}
}

func execFixture(t *testing.T, raw *sql.DB, statements []string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatal(firstLine(statement), err)
		}
	}
}

func firstLine(statement string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(statement), "\n")
	return line
}

func openStorage(t *testing.T, path string) *DB {
	t.Helper()
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	return raw
}

func rawVersion(t *testing.T, raw *sql.DB) int {
	t.Helper()
	var version int
	if err := raw.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

// requireWholeSchema checks that db is at the current version and has
// everything that came after upstream's 150 and that a database of this fork
// could have skipped, or been given late.
func requireWholeSchema(t *testing.T, db *DB) {
	t.Helper()
	if v := countRows(t, db, `SELECT MAX(version) FROM schema_version`); v != CurrentSchemaVersion {
		t.Fatalf("schema version = %d, want %d", v, CurrentSchemaVersion)
	}
	for table, columns := range map[string][]string{
		"message_mutations":    append([]string{"target_flag_color", "target_flag_copy"}, mailActionColumns...),
		"label_mutation_queue": mailActionColumns,
		"folders":              {"shared_mailbox", "shared_role", "mailbox_attributes", "flags_metadata_synced", "keep_content"},
		"accounts":             {"keep_content", "keep_opened"},
		"message_folder_state": {"remote_keywords"},
		"calendar_sources":     {"chosen_color"},
		"mcp_tokens":           {"hint", "auth_version"},
		"mcp_oauth_codes":      {"auth_version"},
		"mcp_oauth_grants":     {"auth_version"},
	} {
		for _, column := range columns {
			if countRows(t, db, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column) != 1 {
				t.Errorf("%s.%s is missing", table, column)
			}
		}
	}
	for _, object := range []struct{ kind, name string }{
		{"index", "idx_message_mutations_action"},
		{"index", "idx_label_mutation_queue_action"},
		{"index", "idx_folders_shared_mailbox"},
		{"index", "policies_one_default"},
		{"index", "policies_priority"},
		{"index", "policy_assignments_target"},
		{"index", "admin_role_scope_groups_group"},
		{"table", "shared_mailboxes"},
		{"table", "shared_mailbox_identities"},
		{"table", "mail_rule_tags"},
		{"table", "message_provider_keywords"},
		{"table", "retired_keyword_labels"},
		{"table", "policies"},
		{"table", "policy_values"},
		{"table", "policy_assignments"},
		{"table", "user_health"},
		{"table", "admin_role_assignments"},
		{"table", "admin_role_scope_groups"},
		{"table", "service_accounts"},
		{"table", "api_tokens"},
		{"table", "mcp_oauth_spent_refresh"},
		{"table", "account_stale_uidnext"},
		{"table", "account_catch_all_domains"},
		{"table", "kept_content_failures"},
		{"table", "kept_ahead_messages"},
		{"table", "folder_keep_content_presets"},
		{"table", "opened_messages"},
		{"table", "mail_rule_age_checks"},
		{"index", "idx_opened_messages_account"},
		{"index", "idx_kept_content_failures_account"},
		{"index", "idx_kept_ahead_messages_account"},
		{"index", "idx_mcp_tokens_grant"},
		{"index", "idx_mcp_oauth_spent_refresh_grant"},
	} {
		if countRows(t, db, `SELECT COUNT(*) FROM sqlite_schema WHERE type = ? AND name = ?`, object.kind, object.name) != 1 {
			t.Errorf("%s %s is missing", object.kind, object.name)
		}
	}
}

// policyState lists the policies, their values and assignments, the admin
// revisions and the administrator roles, so a second move shows even where
// values are upserted. Policies are named rather than identified, as the
// ones the proxy move makes get random ids.
func policyState(t *testing.T, db interface {
	Query(string, ...any) (*sql.Rows, error)
}) []string {
	t.Helper()
	var state []string
	for _, query := range []string{
		`SELECT name || '|' || is_default || '|' || COALESCE(priority, '') || '|' || version FROM policies ORDER BY name`,
		`SELECT p.name || '|' || v.setting_key || '|' || v.value_json FROM policy_values v JOIN policies p ON p.id = v.policy_id ORDER BY p.name, v.setting_key`,
		`SELECT p.name || '|' || a.target_kind || '|' || a.target_id FROM policy_assignments a JOIN policies p ON p.id = a.policy_id ORDER BY p.name, a.target_kind, a.target_id`,
		`SELECT name || '|' || revision FROM admin_revisions ORDER BY name`,
		`SELECT 'role|' || user_id || '|' || role || '|' || scope FROM admin_role_assignments ORDER BY user_id`,
	} {
		rows, err := db.Query(query)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") {
				continue
			}
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			state = append(state, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return state
}

// movedForkSettings is policyState once forkSchema156Settings moved: the
// lists (157), the server exceptions (160) and the proxies (161), each once,
// and root made a super administrator (159).
var movedForkSettings = []string{
	"Default policy|1||4",
	"Mail list exemption|0|1|1",
	"Proxies: Lab|0|2|1",
	`Default policy|mail.allowed_address_domains|["example.com"]`,
	`Default policy|mail.allowed_providers|["gmail"]`,
	`Default policy|mail.allowed_servers|["imap.example.com"]`,
	`Default policy|mail.default_proxy|"office"`,
	`Default policy|mail.private_servers|["http://calendar-test:5232","imap://mail-test:3143","smtp://mail-test:3025"]`,
	`Default policy|mail.proxies|["office"]`,
	`Default policy|mail.unencrypted_servers|["http://calendar-test:5232","imap://mail-test:3143","smtp://mail-test:3025"]`,
	"Mail list exemption|mail.allowed_address_domains|[]",
	"Mail list exemption|mail.allowed_providers|[]",
	"Mail list exemption|mail.allowed_servers|[]",
	`Proxies: Lab|mail.default_proxy|"office"`,
	`Proxies: Lab|mail.proxies|["lab","office"]`,
	"Mail list exemption|user|bob",
	"Proxies: Lab|user|bob",
	"mail_lists_moved|1",
	"policy|4",
	"proxy_access_moved|1",
	"server_exceptions_moved|1",
	"role|root|super_admin|everyone",
}

func requireMovedForkSettings(t *testing.T, got []string) {
	t.Helper()
	if !slices.Equal(got, movedForkSettings) {
		t.Fatalf("policies after the move:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(movedForkSettings, "\n"))
	}
}

func requireForkDataKept(t *testing.T, db *DB) {
	t.Helper()
	var mailbox, role, name string
	if err := db.Read().QueryRow(`SELECT f.shared_mailbox, f.shared_role, m.custom_name FROM folders f JOIN shared_mailboxes m ON m.account_id = f.account_id AND m.email = f.shared_mailbox WHERE f.id = 'team'`).Scan(&mailbox, &role, &name); err != nil || mailbox != "team@example.com" || role != "inbox" || name != "Team" {
		t.Fatalf("shared folder = %q %q %q, %v", mailbox, role, name, err)
	}
	for _, table := range []string{"message_mutations", "label_mutation_queue"} {
		var id, kind, source, rule string
		if err := db.Read().QueryRow(`SELECT action_id, action_kind, action_source, action_rule_id FROM `+table).Scan(&id, &kind, &source, &rule); err != nil || id+kind+source+rule != "" {
			t.Fatalf("%s kept change = %q %q %q %q, %v", table, id, kind, source, rule, err)
		}
	}
}

// schemaShape lists what db's schema is made of, in a stable order, to
// compare two databases' schemas: each column and constraint of a table as
// its SQL defines it, and each index, trigger and view whole, without
// comments and spacing. The order of a table's columns is left out, as a
// migration adds them at the end.
func schemaShape(t *testing.T, db interface {
	Query(string, ...any) (*sql.Rows, error)
}) []string {
	t.Helper()
	rows, err := db.Query(`SELECT type, name, sql FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var shape []string
	for rows.Next() {
		var kind, name, definition string
		if err := rows.Scan(&kind, &name, &definition); err != nil {
			t.Fatal(err)
		}
		definition = schemaCommentPattern.ReplaceAllString(definition, " ")
		definition = schemaSpacePattern.ReplaceAllString(definition, "")
		if kind != "table" {
			shape = append(shape, kind+" "+name+": "+definition)
			continue
		}
		for _, part := range tableParts(definition) {
			shape = append(shape, kind+" "+name+": "+part)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(shape)
	return shape
}

var (
	schemaCommentPattern = regexp.MustCompile(`--[^\n]*`)
	schemaSpacePattern   = regexp.MustCompile(`[\s"]+`)
)

// tableParts splits a CREATE TABLE at the commas between its columns and
// constraints, with what follows its closing bracket first.
func tableParts(definition string) []string {
	open, end := strings.Index(definition, "("), strings.LastIndex(definition, ")")
	if open < 0 || end < open {
		return []string{definition}
	}
	parts := []string{"options " + definition[end+1:]}
	depth, start, body := 0, 0, definition[open+1:end]
	for i, r := range body {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, body[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, body[start:])
}

func requireSameShape(t *testing.T, got, want []string) {
	t.Helper()
	for _, item := range want {
		if !slices.Contains(got, item) {
			t.Errorf("missing %s", item)
		}
	}
	for _, item := range got {
		if !slices.Contains(want, item) {
			t.Errorf("unexpected %s", item)
		}
	}
}

func freshSchemaShape(t *testing.T) []string {
	t.Helper()
	return schemaShape(t, openStorage(t, filepath.Join(t.TempDir(), "fresh.db")).Read())
}

// freshPath makes a new database and returns its path, with it closed.
func freshPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fresh.db")
	if err := openStorage(t, path).Close(); err != nil {
		t.Fatal(err)
	}
	return path
}
