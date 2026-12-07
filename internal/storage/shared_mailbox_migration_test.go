package storage

import (
	"database/sql"
	"fmt"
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
		`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('a1', 'default', 'imap', 'alex@example.com')`,
		`INSERT INTO folders (id, account_id, name, role) VALUES ('own', 'a1', 'INBOX', 'inbox')`,
		`INSERT INTO folders (id, account_id, name, role, shared_mailbox, shared_role) VALUES ('team', 'a1', 'Inbox', 'custom', 'team@example.com', 'inbox')`,
		`INSERT INTO shared_mailboxes (account_id, email, custom_name) VALUES ('a1', 'team@example.com', 'Team')`,
		`INSERT INTO messages (id, account_id, internet_message_id, subject) VALUES (1, 'a1', '<lunch@example.com>', 'Lunch on Friday?')`,
		`INSERT INTO message_mutations (id, account_id, message_id, folder_id, provider_type, kind, target_value) VALUES ('queued', 'a1', 1, 'own', 'imap', 'read', 1)`,
		`INSERT INTO label_mutation_queue (account_id, message_id, folder_id, provider_type, operation, label_name) VALUES ('a1', 1, 'own', 'keyword', 'add', 'Travel')`,
	}
	if schemaFile == "schema_fork_v156.sql" {
		statements = append(statements, forkSchema156Settings...)
	}
	for _, statement := range statements {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatal(firstLine(statement), err)
		}
	}
	return path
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

// requireSchema162 checks that db has everything schema 162 holds that came
// after upstream's 150: the action columns and indexes (151), upstream's 152
// to 161 additions, and the shared mailboxes.
func requireSchema162(t *testing.T, db *DB) {
	t.Helper()
	if v := countRows(t, db, `SELECT MAX(version) FROM schema_version`); v != 162 {
		t.Fatalf("schema version = %d, want 162", v)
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

// A new database starts at 162 with everything.
func TestFreshDatabaseIsAtSchema162(t *testing.T) {
	requireSchema162(t, openStorage(t, filepath.Join(t.TempDir(), "gofer.db")))
}

// A database v0.25.0-aura.4 left, marked 156 by its shared mailboxes and
// without upstream's 156 to 161, gets the policy tables before upstream's
// 157 moves its allowed mail lists into them, then 158 to 161, which make
// the administrator roles and move the server exceptions and who the
// proxies are for into the same tables, then 162. Its shared mailboxes,
// queued changes and old settings rows stay, and opening it again, or
// running 162 again from 161, moves nothing twice.
func TestForkSchema156DatabaseMigratesTo162(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v156.sql")
	db := openStorage(t, path)
	requireSchema162(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireMovedForkSettings(t, policyState(t, db.Read()))
	for table, want := range map[string]int{"mail_allowlist_entries": 3, "mail_security_exceptions": 6, "outbound_proxy_users": 1} {
		if n := countRows(t, db, `SELECT COUNT(*) FROM `+table); n != want {
			t.Fatalf("old %s rows = %d, want %d kept", table, n, want)
		}
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireMovedForkSettings(t, policyState(t, db.Read()))

	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 162`); err != nil {
		t.Fatal(err)
	}
	before := schemaShape(t, db)
	if err := migrateV161ToV162(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema162(t, db)
	requireSameShape(t, schemaShape(t, db), before)
	requireMovedForkSettings(t, policyState(t, db.Read()))
	if n := countRows(t, db, `SELECT COUNT(*) FROM schema_version WHERE version = 162`); n != 1 {
		t.Fatalf("version 162 rows = %d", n)
	}
}

// Each of upstream's moves into the policy tables finds them on a database
// v0.25.0-aura.4 left, also when it is the only one with something to move:
// 160 with server exceptions alone, 161 with proxies alone.
func TestForkSchema156DatabaseMovesEachSettingAlone(t *testing.T) {
	for _, only := range []struct {
		name, keep string
		want       []string
	}{
		{"server exceptions", "mail_security_exceptions", []string{"mail.private_servers", "mail.unencrypted_servers"}},
		{"proxies", "outbound_proxies", []string{"mail.default_proxy", "mail.proxies"}},
	} {
		t.Run(only.name, func(t *testing.T) {
			path := forkDatabase(t, "schema_fork_v156.sql")
			raw := openRaw(t, path)
			for _, table := range []string{"mail_allowlist_exempt_users", "mail_allowlist_entries", "outbound_proxy_users", "outbound_proxies", "mail_security_exceptions"} {
				if table == only.keep || (only.keep == "outbound_proxies" && table == "outbound_proxy_users") {
					continue
				}
				if _, err := raw.Exec(`DELETE FROM ` + table); err != nil {
					t.Fatal(err)
				}
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db := openStorage(t, path)
			requireSchema162(t, db)
			var got []string
			for _, line := range policyState(t, db.Read()) {
				if key, ok := strings.CutPrefix(line, "Default policy|mail."); ok {
					key, _, _ = strings.Cut(key, "|")
					got = append(got, "mail."+key)
				}
			}
			if !slices.Equal(got, only.want) {
				t.Fatalf("Default policy settings = %v, want %v", got, only.want)
			}
		})
	}
}

// A database this fork's earlier builds marked 151, with shared mailboxes but
// no action columns, gets upstream's 152 to 161 and, at 162, the action
// columns upstream's 151 would have added. Its shared mailboxes and queued
// changes stay, and opening it again changes nothing.
func TestForkSchema151DatabaseMigratesTo162(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	db := openStorage(t, path)
	requireSchema162(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	requireForkDataKept(t, db)

	before := schemaShape(t, db)
	if err := migrateV161ToV162(db.Write()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	again := openStorage(t, path)
	requireSameShape(t, schemaShape(t, again), before)
	if n := countRows(t, again, `SELECT COUNT(*) FROM schema_version WHERE version = 162`); n != 1 {
		t.Fatalf("version 162 rows = %d", n)
	}
}

// A database at upstream's 161 gets the shared mailboxes and keeps its
// folders, policies and administrator roles.
func TestUpstreamSchema161DatabaseMigratesTo162(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	for _, statement := range []string{
		`INSERT INTO accounts (id, email_address) VALUES ('a1', 'alex@example.com')`,
		`INSERT INTO folders (id, account_id, name, role) VALUES ('f1', 'a1', 'INBOX', 'inbox')`,
		`INSERT INTO policies (id, name, name_normalized, is_default, created_at, updated_at) VALUES ('default', 'Default policy', 'default policy', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO users (id, username, username_normalized, name, user_type, is_admin) VALUES ('root', 'root', 'root', 'Root', 'management', 1)`,
		`INSERT INTO admin_role_assignments (user_id, role, scope, updated_at) VALUES ('root', 'super_admin', 'everyone', CURRENT_TIMESTAMP)`,
		withoutSharedMailboxes,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (161)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema162(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	var mailbox, role string
	if err := db.Read().QueryRow(`SELECT shared_mailbox, shared_role FROM folders WHERE id = 'f1'`).Scan(&mailbox, &role); err != nil || mailbox != "" || role != "" {
		t.Fatalf("kept folder = %q %q, %v", mailbox, role, err)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM policies`); n != 1 {
		t.Fatalf("policies = %d, want the one kept", n)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM admin_role_assignments`); n != 1 {
		t.Fatalf("administrator roles = %d, want the one kept", n)
	}
	for _, statement := range []string{
		`INSERT INTO shared_mailboxes (account_id, email) VALUES ('a1', 'team@example.com')`,
		`INSERT INTO shared_mailbox_identities (identity_id, account_id, mailbox_email) VALUES ('i1', 'a1', 'team@example.com')`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
}

// Running the migration twice from 161 adds everything once.
func TestMigrateV161ToV162Twice(t *testing.T) {
	db := openStorage(t, filepath.Join(t.TempDir(), "gofer.db"))
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(withoutSharedMailboxes + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (161)`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if err := migrateV161ToV162(db.Write()); err != nil {
			t.Fatal("run", run, err)
		}
	}
	requireSchema162(t, db)
	requireSameShape(t, schemaShape(t, db), want)
}

// A fork database whose upgrade stopped partway, after upstream's 153 for
// one marked 151, or after any of upstream's 157 to 161 for one marked 156,
// finishes on the next start.
func TestForkDatabaseStoppedPartwayFinishesOnNextStart(t *testing.T) {
	fork156 := []func(*sql.DB) error{ensurePolicyTables, migrateV156ToV157, migrateV157ToV158, migrateV158ToV159, migrateV159ToV160, migrateV160ToV161}
	stops := []struct {
		schema string
		steps  []func(*sql.DB) error
	}{
		{"schema_fork_v151.sql", []func(*sql.DB) error{migrateV151ToV152, migrateV152ToV153}},
		{"schema_fork_v156.sql", fork156[:1]},
	}
	for n := 2; n <= len(fork156); n++ {
		stops = append(stops, struct {
			schema string
			steps  []func(*sql.DB) error
		}{"schema_fork_v156.sql", fork156[:n]})
	}
	for _, stop := range stops {
		t.Run(fmt.Sprintf("%s+%d", stop.schema, len(stop.steps)), func(t *testing.T) {
			path := forkDatabase(t, stop.schema)
			raw := openRaw(t, path)
			for _, migrate := range stop.steps {
				if err := migrate(raw); err != nil {
					t.Fatal(err)
				}
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db := openStorage(t, path)
			requireSchema162(t, db)
			requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
			requireForkDataKept(t, db)
			if stop.schema == "schema_fork_v156.sql" {
				requireMovedForkSettings(t, policyState(t, db.Read()))
			}
		})
	}
}

// A database left at 161 with only part of 162 in place, such as the folder
// columns without the shared tables, is completed.
func TestPartlyMigratedSchema162IsCompletedOnNextStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(`DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (161)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema162(t, db)
	requireSameShape(t, schemaShape(t, db), want)
}

// When 162 fails, Gofer doesn't start, and nothing of 162 is kept: the
// database stays at 161 without the action columns. Once the cause is gone
// the next start migrates it.
func TestFailedMigrationTo162KeepsNothingAndStopsStart(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	raw := openRaw(t, path)
	if _, err := raw.Exec(`CREATE TRIGGER interrupt_162 BEFORE INSERT ON schema_version WHEN NEW.version = 162 BEGIN SELECT RAISE(ABORT, 'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := New(path); err == nil {
		db.Close()
		t.Fatal("New() opened a database whose migration to 162 failed")
	} else if !strings.Contains(err.Error(), "migrate v161 to v162") {
		t.Fatalf("New() error = %v", err)
	}

	raw = openRaw(t, path)
	if version := rawVersion(t, raw); version != 161 {
		t.Fatalf("version after the failed migration = %d", version)
	}
	var actionColumns int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('message_mutations') WHERE name LIKE 'action_%'`).Scan(&actionColumns); err != nil || actionColumns != 0 {
		t.Fatalf("action columns kept from the failed migration = %d, %v", actionColumns, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER interrupt_162`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	requireSchema162(t, openStorage(t, path))
}

// When one of upstream's moves fails on a fork-156 database, Gofer doesn't
// start and that move keeps nothing: the version stays where the previous
// step left it. The next start completes every move once.
func TestFailedMoveOnForkSchema156KeepsNothingAndStopsStart(t *testing.T) {
	for _, fail := range []struct {
		version int
		step    string
	}{
		{157, "migrate v156 to v157"},
		{160, "migrate v159 to v160"},
		{161, "migrate v160 to v161"},
	} {
		t.Run(fail.step, func(t *testing.T) {
			path := forkDatabase(t, "schema_fork_v156.sql")
			raw := openRaw(t, path)
			trigger := fmt.Sprintf(`CREATE TRIGGER interrupt BEFORE INSERT ON schema_version WHEN NEW.version = %d BEGIN SELECT RAISE(ABORT, 'interrupted'); END`, fail.version)
			if _, err := raw.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			if db, err := New(path); err == nil {
				db.Close()
				t.Fatalf("New() opened a database whose migration to %d failed", fail.version)
			} else if !strings.Contains(err.Error(), fail.step) {
				t.Fatalf("New() error = %v", err)
			}

			raw = openRaw(t, path)
			if version := rawVersion(t, raw); version != fail.version-1 {
				t.Fatalf("version after the failed migration = %d", version)
			}
			state := policyState(t, raw)
			for _, line := range state {
				if strings.Contains(line, "server_exceptions_moved") && fail.version <= 160 {
					t.Fatalf("server exceptions moved by a failed start: %v", state)
				}
				if strings.Contains(line, "proxy_access_moved") {
					t.Fatalf("proxies moved by a failed start: %v", state)
				}
			}
			if fail.version == 157 && len(state) != 0 {
				t.Fatalf("policies kept from the failed move: %v", state)
			}
			if _, err := raw.Exec(`DROP TRIGGER interrupt`); err != nil {
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db := openStorage(t, path)
			requireSchema162(t, db)
			requireMovedForkSettings(t, policyState(t, db.Read()))
		})
	}
}

// Managed mode upgrades its central and user databases in place, without
// New(): a fork-156 central database moves its settings there, and a
// fork-156 user database reaches 162 with its guards.
func TestUpgradeStorageDatabaseMigratesForkSchema156(t *testing.T) {
	t.Run("central", func(t *testing.T) {
		path := forkDatabase(t, "schema_fork_v156.sql")
		if err := upgradeStorageDatabase(t.Context(), path, ""); err != nil {
			t.Fatal(err)
		}
		raw := openRaw(t, path)
		defer raw.Close()
		if version := rawVersion(t, raw); version != 162 {
			t.Fatalf("version = %d", version)
		}
		requireMovedForkSettings(t, policyState(t, raw))
		if err := upgradeStorageDatabase(t.Context(), path, ""); err != nil {
			t.Fatal(err)
		}
		requireMovedForkSettings(t, policyState(t, raw))
	})
	t.Run("user", func(t *testing.T) {
		m := newUserStoreTestManager(t, newUserStoreTestSystem(t), UserStoreOptions{MaxOpen: 1})
		for _, owner := range []string{"alice", "bob"} {
			lease, err := m.Acquire(t.Context(), owner)
			if err != nil {
				t.Fatal(err)
			}
			lease.Release()
		}
		path := m.userPath("alice")
		raw := openRaw(t, path)
		defer raw.Close()
		if _, err := raw.Exec(asForkSchema156); err != nil {
			t.Fatal(err)
		}
		if err := upgradeStorageDatabase(t.Context(), path, "alice"); err != nil {
			t.Fatal(err)
		}
		if version := rawVersion(t, raw); version != 162 {
			t.Fatalf("version = %d", version)
		}
		for _, table := range []string{"policies", "policy_values", "policy_assignments", "user_health", "admin_role_assignments", "admin_role_scope_groups"} {
			var n int
			if err := raw.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s after the upgrade = %d, %v", table, n, err)
			}
		}
		if _, err := raw.Exec(`INSERT INTO users (id, username, username_normalized, name) VALUES ('mallory', 'mallory', 'mallory', 'Mallory')`); err == nil {
			t.Fatal("the user database's guards are gone after the upgrade")
		}
		lease, err := m.Acquire(t.Context(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		lease.Release()
	})
}

// The per-user storage migration accepts a fork database at 151, one whose
// upgrade stopped at 153, one at 156 and one at 156 that reached any of 157
// to 161, an upstream database at 161 and a current one, judging each by
// the columns and tables it holds: it copies the shared mailboxes where
// there are some and leaves what is absent to its defaults.
func TestUserStorageMigrationPreflightAcceptsForkSchemas(t *testing.T) {
	mark := func(version int) string {
		return fmt.Sprintf(`DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (%d)`, version)
	}
	for _, fork := range []struct {
		name     string
		version  int
		shape    string
		shared   bool
		actions  bool
		policies bool
	}{
		{"fork-151", 151, asForkSchema151, true, false, false},
		{"fork-153", 153, asForkSchema151 + `; ` + mailRuleTagsTableSQL + `; ` + mark(153), true, false, false},
		{"fork-156", 156, asForkSchema156, true, true, false},
		{"fork-156-at-157", 157, withoutAdminRoles + `; DROP TABLE user_health; ` + mark(157), true, true, true},
		{"fork-156-at-158", 158, withoutAdminRoles + `; ` + mark(158), true, true, true},
		{"fork-156-at-159", 159, mark(159), true, true, true},
		{"fork-156-at-160", 160, mark(160), true, true, true},
		{"fork-156-at-161", 161, mark(161), true, true, true},
		{"upstream-161", 161, withoutSharedMailboxes + `; ` + mark(161), false, true, true},
		{"current-162", 162, ``, true, true, true},
	} {
		t.Run(fork.name, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			migrationFixtureSQL(t, db, `INSERT INTO shared_mailboxes (account_id, email) VALUES ('alice-mail', 'team@example.com')`)
			if fork.shape != "" {
				migrationFixtureSQL(t, db, fork.shape)
			}
			path := db.Path()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			report, err := InspectUserStorageMigration(t.Context(), path)
			if err != nil || report.SchemaVersion != fork.version || report.TargetSchemaVersion != 162 {
				t.Fatal("schema rejected", report, err)
			}
			seen := map[string]UserStorageMigrationTable{}
			for _, table := range report.Tables {
				seen[table.Name] = table
			}
			if migrationHasColumn(seen["folders"], "shared_mailbox") != fork.shared || migrationHasColumn(seen["folders"], "shared_role") != fork.shared {
				t.Fatal("shared folder columns misreported", seen["folders"])
			}
			for _, name := range []string{"message_mutations", "label_mutation_queue"} {
				if migrationHasColumn(seen[name], "action_id") != fork.actions {
					t.Fatal("action columns misreported", seen[name])
				}
			}
			if _, ok := seen["shared_mailboxes"]; ok != fork.shared || (fork.shared && seen["shared_mailboxes"].Rows != 1) {
				t.Fatal("shared mailboxes misreported", seen["shared_mailboxes"])
			}
			if _, ok := seen["policies"]; ok != fork.policies {
				t.Fatal("policies misreported", seen["policies"])
			}
			if _, ok := seen["admin_role_assignments"]; ok != (fork.version >= 159) {
				t.Fatal("administrator roles misreported", seen["admin_role_assignments"])
			}
		})
	}
}
