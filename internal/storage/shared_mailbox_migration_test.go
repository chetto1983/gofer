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
// Gofer's schema 158: no shared mailbox columns, tables or index.
const withoutSharedMailboxes = `DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; ALTER TABLE folders DROP COLUMN shared_mailbox; ALTER TABLE folders DROP COLUMN shared_role`

// withoutUpstream156To158 drops what upstream's 156 to 158 add: the policy
// tables and the health snapshots.
const withoutUpstream156To158 = `DROP TABLE policy_values; DROP TABLE policy_assignments; DROP TABLE policies; DROP TABLE user_health`

// asForkSchema151 gives a current database the shape this fork's earlier
// builds left: upstream's schema 150 with the shared mailboxes, marked 151,
// without upstream's 151 action columns and its 152 to 158 additions.
const asForkSchema151 = withoutUpstream156To158 + `; ALTER TABLE calendar_sources DROP COLUMN chosen_color;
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
// 156 to 158.
const asForkSchema156 = withoutUpstream156To158 + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (156)`

// forkDatabase writes a database as one of this fork's earlier builds made
// it, from that build's schema.sql (testdata), with a shared mailbox, one of
// its folders and queued changes, and returns its path. The schema 156 one
// also limits mail to allowed lists and exempts bob from them, which
// upstream's 157 moves into policies.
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
		statements = append(statements,
			`INSERT INTO users (id, username, username_normalized, name) VALUES ('bob', 'bob', 'bob', 'Bob')`,
			`INSERT INTO mail_allowlist_entries (id, kind, value) VALUES ('e1', 'server', 'imap.example.com'), ('e2', 'domain', 'example.com'), ('e3', 'provider', 'gmail')`,
			`INSERT INTO mail_allowlist_exempt_users (user_id) VALUES ('bob')`,
		)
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

// requireSchema159 checks that db has everything schema 159 holds that came
// after upstream's 150: the action columns and indexes (151), upstream's 152
// to 158 additions, and the shared mailboxes.
func requireSchema159(t *testing.T, db *DB) {
	t.Helper()
	if v := countRows(t, db, `SELECT MAX(version) FROM schema_version`); v != 159 {
		t.Fatalf("schema version = %d, want 159", v)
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
		{"table", "shared_mailboxes"},
		{"table", "shared_mailbox_identities"},
		{"table", "mail_rule_tags"},
		{"table", "message_provider_keywords"},
		{"table", "retired_keyword_labels"},
		{"table", "policies"},
		{"table", "policy_values"},
		{"table", "policy_assignments"},
		{"table", "user_health"},
	} {
		if countRows(t, db, `SELECT COUNT(*) FROM sqlite_schema WHERE type = ? AND name = ?`, object.kind, object.name) != 1 {
			t.Errorf("%s %s is missing", object.kind, object.name)
		}
	}
}

// policyState lists the policies, their values and assignments and the
// admin revisions, so a second move shows even where values are upserted.
func policyState(t *testing.T, db interface {
	Query(string, ...any) (*sql.Rows, error)
}) []string {
	t.Helper()
	var state []string
	for _, query := range []string{
		`SELECT id || '|' || name || '|' || is_default || '|' || COALESCE(priority, '') || '|' || version FROM policies ORDER BY id`,
		`SELECT policy_id || '|' || setting_key || '|' || value_json FROM policy_values ORDER BY policy_id, setting_key`,
		`SELECT policy_id || '|' || target_kind || '|' || target_id FROM policy_assignments ORDER BY policy_id, target_kind, target_id`,
		`SELECT name || '|' || revision FROM admin_revisions ORDER BY name`,
	} {
		rows, err := db.Query(query)
		if err != nil {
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

// movedForkLists is policyState after forkDatabase's schema 156 lists moved.
var movedForkLists = []string{
	"default|Default policy|1||1",
	"mail-exemption|Mail list exemption|0|1|1",
	`default|mail.allowed_address_domains|["example.com"]`,
	`default|mail.allowed_providers|["gmail"]`,
	`default|mail.allowed_servers|["imap.example.com"]`,
	"mail-exemption|mail.allowed_address_domains|[]",
	"mail-exemption|mail.allowed_providers|[]",
	"mail-exemption|mail.allowed_servers|[]",
	"mail-exemption|user|bob",
	"mail_lists_moved|1",
	"policy|1",
}

func requireMovedForkLists(t *testing.T, got []string) {
	t.Helper()
	if !slices.Equal(got, movedForkLists) {
		t.Fatalf("policies after the move:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(movedForkLists, "\n"))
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

// A new database starts at 159 with everything.
func TestFreshDatabaseIsAtSchema159(t *testing.T) {
	requireSchema159(t, openStorage(t, filepath.Join(t.TempDir(), "gofer.db")))
}

// A database v0.25.0-aura.4 left, marked 156 by its shared mailboxes and
// without upstream's 156 to 158, gets the policy tables before upstream's
// 157 moves its allowed mail lists into them, then 158 and 159. Its shared
// mailboxes, queued changes and lists stay, and opening it again, or
// running 159 again from 158, moves nothing twice.
func TestForkSchema156DatabaseMigratesTo159(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v156.sql")
	db := openStorage(t, path)
	requireSchema159(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireMovedForkLists(t, policyState(t, db.Read()))
	if n := countRows(t, db, `SELECT COUNT(*) FROM mail_allowlist_entries`); n != 3 {
		t.Fatalf("old allowed mail list rows = %d, want them kept", n)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireMovedForkLists(t, policyState(t, db.Read()))

	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 159`); err != nil {
		t.Fatal(err)
	}
	before := schemaShape(t, db)
	if err := migrateV158ToV159(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema159(t, db)
	requireSameShape(t, schemaShape(t, db), before)
	requireMovedForkLists(t, policyState(t, db.Read()))
	if n := countRows(t, db, `SELECT COUNT(*) FROM schema_version WHERE version = 159`); n != 1 {
		t.Fatalf("version 159 rows = %d", n)
	}
}

// A database this fork's earlier builds marked 151, with shared mailboxes but
// no action columns, gets upstream's 152 to 158 and, at 159, the action
// columns upstream's 151 would have added. Its shared mailboxes and queued
// changes stay, and opening it again changes nothing.
func TestForkSchema151DatabaseMigratesTo159(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	db := openStorage(t, path)
	requireSchema159(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	requireForkDataKept(t, db)

	before := schemaShape(t, db)
	if err := migrateV158ToV159(db.Write()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	again := openStorage(t, path)
	requireSameShape(t, schemaShape(t, again), before)
	if n := countRows(t, again, `SELECT COUNT(*) FROM schema_version WHERE version = 159`); n != 1 {
		t.Fatalf("version 159 rows = %d", n)
	}
}

// A database at upstream's 158 gets the shared mailboxes and keeps its
// folders and policies.
func TestUpstreamSchema158DatabaseMigratesTo159(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	for _, statement := range []string{
		`INSERT INTO accounts (id, email_address) VALUES ('a1', 'alex@example.com')`,
		`INSERT INTO folders (id, account_id, name, role) VALUES ('f1', 'a1', 'INBOX', 'inbox')`,
		`INSERT INTO policies (id, name, name_normalized, is_default, created_at, updated_at) VALUES ('default', 'Default policy', 'default policy', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		withoutSharedMailboxes,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (158)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema159(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	var mailbox, role string
	if err := db.Read().QueryRow(`SELECT shared_mailbox, shared_role FROM folders WHERE id = 'f1'`).Scan(&mailbox, &role); err != nil || mailbox != "" || role != "" {
		t.Fatalf("kept folder = %q %q, %v", mailbox, role, err)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM policies`); n != 1 {
		t.Fatalf("policies = %d, want the one kept", n)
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

// Running the migration twice from 158 adds everything once.
func TestMigrateV158ToV159Twice(t *testing.T) {
	db := openStorage(t, filepath.Join(t.TempDir(), "gofer.db"))
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(withoutSharedMailboxes + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (158)`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if err := migrateV158ToV159(db.Write()); err != nil {
			t.Fatal("run", run, err)
		}
	}
	requireSchema159(t, db)
	requireSameShape(t, schemaShape(t, db), want)
}

// A fork database whose upgrade stopped partway, after upstream's 153 for
// one marked 151, or after upstream's 157 or 158 for one marked 156,
// finishes on the next start.
func TestForkDatabaseStoppedPartwayFinishesOnNextStart(t *testing.T) {
	for _, stop := range []struct {
		schema string
		steps  []func(*sql.DB) error
	}{
		{"schema_fork_v151.sql", []func(*sql.DB) error{migrateV151ToV152, migrateV152ToV153}},
		{"schema_fork_v156.sql", []func(*sql.DB) error{ensurePolicyTables, migrateV156ToV157}},
		{"schema_fork_v156.sql", []func(*sql.DB) error{ensurePolicyTables, migrateV156ToV157, migrateV157ToV158}},
	} {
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
			requireSchema159(t, db)
			requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
			requireForkDataKept(t, db)
			if stop.schema == "schema_fork_v156.sql" {
				requireMovedForkLists(t, policyState(t, db.Read()))
			}
		})
	}
}

// A database left at 158 with only part of 159 in place, such as the folder
// columns without the shared tables, is completed.
func TestPartlyMigratedSchema159IsCompletedOnNextStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(`DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (158)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema159(t, db)
	requireSameShape(t, schemaShape(t, db), want)
}

// When 159 fails, Gofer doesn't start, and nothing of 159 is kept: the
// database stays at 158 without the action columns. Once the cause is gone
// the next start migrates it.
func TestFailedMigrationTo159KeepsNothingAndStopsStart(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	raw := openRaw(t, path)
	if _, err := raw.Exec(`CREATE TRIGGER interrupt_159 BEFORE INSERT ON schema_version WHEN NEW.version = 159 BEGIN SELECT RAISE(ABORT, 'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := New(path); err == nil {
		db.Close()
		t.Fatal("New() opened a database whose migration to 159 failed")
	} else if !strings.Contains(err.Error(), "migrate v158 to v159") {
		t.Fatalf("New() error = %v", err)
	}

	raw = openRaw(t, path)
	if version := rawVersion(t, raw); version != 158 {
		t.Fatalf("version after the failed migration = %d", version)
	}
	var actionColumns int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('message_mutations') WHERE name LIKE 'action_%'`).Scan(&actionColumns); err != nil || actionColumns != 0 {
		t.Fatalf("action columns kept from the failed migration = %d, %v", actionColumns, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER interrupt_159`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	requireSchema159(t, openStorage(t, path))
}

// When the move of a fork-156 database's allowed mail lists fails, Gofer
// doesn't start and nothing is moved; the policy tables the repair added
// before it stay, empty, and the next start moves the lists once.
func TestFailedListMoveOnForkSchema156MovesNothingAndStopsStart(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v156.sql")
	raw := openRaw(t, path)
	if _, err := raw.Exec(`CREATE TRIGGER interrupt_157 BEFORE INSERT ON schema_version WHEN NEW.version = 157 BEGIN SELECT RAISE(ABORT, 'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := New(path); err == nil {
		db.Close()
		t.Fatal("New() opened a database whose migration to 157 failed")
	} else if !strings.Contains(err.Error(), "migrate v156 to v157") {
		t.Fatalf("New() error = %v", err)
	}

	raw = openRaw(t, path)
	if version := rawVersion(t, raw); version != 156 {
		t.Fatalf("version after the failed migration = %d", version)
	}
	if state := policyState(t, raw); len(state) != 0 {
		t.Fatalf("policies kept from the failed move: %v", state)
	}
	if _, err := raw.Exec(`DROP TRIGGER interrupt_157`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db := openStorage(t, path)
	requireSchema159(t, db)
	requireMovedForkLists(t, policyState(t, db.Read()))
}

// Managed mode upgrades its central and user databases in place, without
// New(): a fork-156 central database moves its lists there, and a fork-156
// user database reaches 159 with its guards.
func TestUpgradeStorageDatabaseMigratesForkSchema156(t *testing.T) {
	t.Run("central", func(t *testing.T) {
		path := forkDatabase(t, "schema_fork_v156.sql")
		if err := upgradeStorageDatabase(t.Context(), path, ""); err != nil {
			t.Fatal(err)
		}
		raw := openRaw(t, path)
		defer raw.Close()
		if version := rawVersion(t, raw); version != 159 {
			t.Fatalf("version = %d", version)
		}
		requireMovedForkLists(t, policyState(t, raw))
		if err := upgradeStorageDatabase(t.Context(), path, ""); err != nil {
			t.Fatal(err)
		}
		requireMovedForkLists(t, policyState(t, raw))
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
		if version := rawVersion(t, raw); version != 159 {
			t.Fatalf("version = %d", version)
		}
		for _, table := range []string{"policies", "policy_values", "policy_assignments", "user_health"} {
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
// upgrade stopped at 153, one at 156 and one at 156 that reached 157 or 158,
// judging each by the columns and tables it holds: it copies the shared
// mailboxes and leaves what is absent to its defaults.
func TestUserStorageMigrationPreflightAcceptsForkSchemas(t *testing.T) {
	for _, fork := range []struct {
		name    string
		version int
		shape   string
	}{
		{"fork-151", 151, asForkSchema151},
		{"fork-153", 153, asForkSchema151 + `; ` + mailRuleTagsTableSQL + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (153)`},
		{"fork-156", 156, asForkSchema156},
		{"fork-156-at-157", 157, `DROP TABLE user_health; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (157)`},
		{"fork-156-at-158", 158, `DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (158)`},
	} {
		t.Run(fork.name, func(t *testing.T) {
			db := sharedMigrationFixture(t)
			migrationFixtureSQL(t, db, `INSERT INTO shared_mailboxes (account_id, email) VALUES ('alice-mail', 'team@example.com')`)
			migrationFixtureSQL(t, db, fork.shape)
			path := db.Path()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			report, err := InspectUserStorageMigration(t.Context(), path)
			if err != nil || report.SchemaVersion != fork.version || report.TargetSchemaVersion != 159 {
				t.Fatal("fork schema rejected", report, err)
			}
			seen := map[string]UserStorageMigrationTable{}
			for _, table := range report.Tables {
				seen[table.Name] = table
			}
			if !migrationHasColumn(seen["folders"], "shared_mailbox") || !migrationHasColumn(seen["folders"], "shared_role") {
				t.Fatal("shared folder columns not copied", seen["folders"])
			}
			wantActions := fork.version >= 156
			for _, name := range []string{"message_mutations", "label_mutation_queue"} {
				if migrationHasColumn(seen[name], "action_id") != wantActions {
					t.Fatal("action columns misreported", seen[name])
				}
			}
			if seen["shared_mailboxes"].Rows != 1 {
				t.Fatal("shared mailboxes not copied", seen["shared_mailboxes"])
			}
			if _, ok := seen["policies"]; ok != (fork.version >= 157) {
				t.Fatal("policies misreported", seen["policies"])
			}
		})
	}
}
