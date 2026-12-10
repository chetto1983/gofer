package storage

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// withoutSharedMailboxes gives a current database the shape of upstream
// Gofer's schema 161: no shared mailbox columns, tables or index.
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
const asForkSchema151 = withoutUpstream156To161 + `; ALTER TABLE calendar_sources DROP COLUMN chosen_color;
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
const asForkSchema156 = withoutUpstream156To161 + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (156)`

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
// it, from that build's schema.sql (testdata), with a shared mailbox, one of
// its folders and queued changes, and returns its path. The schema 156 one
// also holds forkSchema156Settings.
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
		`INSERT INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`,
	}
	statements = append(statements, forkData("default")...)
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

// requireSchema163 checks that db has everything schema 163 holds that came
// after upstream's 150: the action columns and indexes (151), upstream's 152
// to 162 additions, and the shared mailboxes.
func requireSchema163(t *testing.T, db *DB) {
	t.Helper()
	if v := countRows(t, db, `SELECT MAX(version) FROM schema_version`); v != 163 {
		t.Fatalf("schema version = %d, want 163", v)
	}
	for table, columns := range map[string][]string{
		"message_mutations":    mailActionColumns,
		"label_mutation_queue": mailActionColumns,
		"folders":              {"shared_mailbox", "shared_role", "mailbox_attributes", "flags_metadata_synced"},
		"message_folder_state": {"remote_keywords"},
		"calendar_sources":     {"chosen_color"},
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

// schemaShape lists db's tables with their columns, and its indexes, in a
// stable order, to compare two databases' schemas.
func schemaShape(t *testing.T, db *DB) []string {
	t.Helper()
	rows, err := db.Read().Query(`SELECT s.type, s.name, COALESCE(c.name, '') FROM sqlite_schema s
		LEFT JOIN pragma_table_info(s.name) c ON s.type = 'table'
		WHERE s.type IN ('table', 'index') AND s.name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var shape []string
	for rows.Next() {
		var kind, name, column string
		if err := rows.Scan(&kind, &name, &column); err != nil {
			t.Fatal(err)
		}
		shape = append(shape, kind+" "+name+" "+column)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(shape)
	return shape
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
	return schemaShape(t, openStorage(t, filepath.Join(t.TempDir(), "fresh.db")))
}
