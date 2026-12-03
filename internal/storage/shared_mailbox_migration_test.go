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
// Gofer's schema 155: no shared mailbox columns, tables or index.
const withoutSharedMailboxes = `DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; ALTER TABLE folders DROP COLUMN shared_mailbox; ALTER TABLE folders DROP COLUMN shared_role`

// asForkSchema151 gives a current database the shape this fork's earlier
// builds left: upstream's schema 150 with the shared mailboxes, marked 151,
// without upstream's 151 action columns and its 152 to 155 additions.
const asForkSchema151 = `ALTER TABLE calendar_sources DROP COLUMN chosen_color;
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

// forkSchema151Database writes a database as this fork's earlier builds
// made it, from their schema.sql (testdata), with a shared mailbox, one of
// its folders and queued changes, and returns its path.
func forkSchema151Database(t *testing.T) string {
	t.Helper()
	schema, err := os.ReadFile(filepath.Join("testdata", "schema_fork_v151.sql"))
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
	for _, statement := range []string{
		string(schema),
		`INSERT INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`,
		`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('a1', 'default', 'imap', 'alex@example.com')`,
		`INSERT INTO folders (id, account_id, name, role) VALUES ('own', 'a1', 'INBOX', 'inbox')`,
		`INSERT INTO folders (id, account_id, name, role, shared_mailbox, shared_role) VALUES ('team', 'a1', 'Inbox', 'custom', 'team@example.com', 'inbox')`,
		`INSERT INTO shared_mailboxes (account_id, email, custom_name) VALUES ('a1', 'team@example.com', 'Team')`,
		`INSERT INTO messages (id, account_id, internet_message_id, subject) VALUES (1, 'a1', '<lunch@example.com>', 'Lunch on Friday?')`,
		`INSERT INTO message_mutations (id, account_id, message_id, folder_id, provider_type, kind, target_value) VALUES ('queued', 'a1', 1, 'own', 'imap', 'read', 1)`,
		`INSERT INTO label_mutation_queue (account_id, message_id, folder_id, provider_type, operation, label_name) VALUES ('a1', 1, 'own', 'keyword', 'add', 'Travel')`,
	} {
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

// requireSchema156 checks that db has everything schema 156 holds that came
// after upstream's 150: the action columns and indexes (151), upstream's 152
// to 155 additions, and the shared mailboxes.
func requireSchema156(t *testing.T, db *DB) {
	t.Helper()
	if v := countRows(t, db, `SELECT MAX(version) FROM schema_version`); v != 156 {
		t.Fatalf("schema version = %d, want 156", v)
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
		{"table", "shared_mailboxes"},
		{"table", "shared_mailbox_identities"},
		{"table", "mail_rule_tags"},
		{"table", "message_provider_keywords"},
		{"table", "retired_keyword_labels"},
	} {
		if countRows(t, db, `SELECT COUNT(*) FROM sqlite_schema WHERE type = ? AND name = ?`, object.kind, object.name) != 1 {
			t.Errorf("%s %s is missing", object.kind, object.name)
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

// A new database starts at 156 with everything.
func TestFreshDatabaseIsAtSchema156(t *testing.T) {
	requireSchema156(t, openStorage(t, filepath.Join(t.TempDir(), "gofer.db")))
}

// A database this fork's earlier builds marked 151, with shared mailboxes but
// no action columns, gets upstream's 152 to 155 and, at 156, the action
// columns upstream's 151 would have added. Its shared mailboxes and queued
// changes stay, and opening it again changes nothing.
func TestForkSchema151DatabaseMigratesTo156(t *testing.T) {
	path := forkSchema151Database(t)
	db := openStorage(t, path)
	requireSchema156(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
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

	before := schemaShape(t, db)
	if err := migrateV155ToV156(db.Write()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	again := openStorage(t, path)
	requireSameShape(t, schemaShape(t, again), before)
	if n := countRows(t, again, `SELECT COUNT(*) FROM schema_version WHERE version = 156`); n != 1 {
		t.Fatalf("version 156 rows = %d", n)
	}
}

// A database at upstream's 155 gets the shared mailboxes and keeps its
// folders.
func TestUpstreamSchema155DatabaseMigratesTo156(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	for _, statement := range []string{
		`INSERT INTO accounts (id, email_address) VALUES ('a1', 'alex@example.com')`,
		`INSERT INTO folders (id, account_id, name, role) VALUES ('f1', 'a1', 'INBOX', 'inbox')`,
		withoutSharedMailboxes,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (155)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema156(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	var mailbox, role string
	if err := db.Read().QueryRow(`SELECT shared_mailbox, shared_role FROM folders WHERE id = 'f1'`).Scan(&mailbox, &role); err != nil || mailbox != "" || role != "" {
		t.Fatalf("kept folder = %q %q, %v", mailbox, role, err)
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

// Running the migration twice from 155 adds everything once.
func TestMigrateV155ToV156Twice(t *testing.T) {
	db := openStorage(t, filepath.Join(t.TempDir(), "gofer.db"))
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(withoutSharedMailboxes + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (155)`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if err := migrateV155ToV156(db.Write()); err != nil {
			t.Fatal("run", run, err)
		}
	}
	requireSchema156(t, db)
	requireSameShape(t, schemaShape(t, db), want)
}

// A fork database whose upgrade stopped after upstream's 153, before the
// action columns, finishes on the next start.
func TestForkDatabaseStoppedAt153FinishesOnNextStart(t *testing.T) {
	path := forkSchema151Database(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	for _, migrate := range []func(*sql.DB) error{migrateV151ToV152, migrateV152ToV153} {
		if err := migrate(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db := openStorage(t, path)
	requireSchema156(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
}

// A database left at 155 with only part of 156 in place, such as the action
// columns and the folder columns without the tables, is completed.
func TestPartlyMigratedSchema156IsCompletedOnNextStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(`DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (155)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema156(t, db)
	requireSameShape(t, schemaShape(t, db), want)
}

// When 156 fails, Gofer doesn't start, and nothing of 156 is kept: the
// database stays at 155 without the action columns. Once the cause is gone
// the next start migrates it.
func TestFailedMigrationTo156KeepsNothingAndStopsStart(t *testing.T) {
	path := forkSchema151Database(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec(`CREATE TRIGGER interrupt_156 BEFORE INSERT ON schema_version WHEN NEW.version = 156 BEGIN SELECT RAISE(ABORT, 'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := New(path); err == nil {
		db.Close()
		t.Fatal("New() opened a database whose migration to 156 failed")
	} else if !strings.Contains(err.Error(), "migrate v155 to v156") {
		t.Fatalf("New() error = %v", err)
	}

	raw, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	var version, actionColumns int
	if err := raw.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 155 {
		t.Fatalf("version after the failed migration = %d, %v", version, err)
	}
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('message_mutations') WHERE name LIKE 'action_%'`).Scan(&actionColumns); err != nil || actionColumns != 0 {
		t.Fatalf("action columns kept from the failed migration = %d, %v", actionColumns, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER interrupt_156`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db := openStorage(t, path)
	requireSchema156(t, db)
}

// The per-user storage migration accepts a fork database at 151, and one
// whose upgrade stopped at 153, copying the shared mailboxes and leaving the
// action columns it lacks to their defaults.
func TestUserStorageMigrationPreflightAcceptsForkSchema151(t *testing.T) {
	for _, version := range []int{151, 153} {
		t.Run(fmt.Sprintf("fork-%d", version), func(t *testing.T) {
			db := sharedMigrationFixture(t)
			migrationFixtureSQL(t, db, `INSERT INTO shared_mailboxes (account_id, email) VALUES ('alice-mail', 'team@example.com')`)
			migrationFixtureSQL(t, db, asForkSchema151)
			if version == 153 {
				migrationFixtureSQL(t, db, mailRuleTagsTableSQL+`; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (153)`)
			}
			path := db.Path()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			report, err := InspectUserStorageMigration(t.Context(), path)
			if err != nil || report.SchemaVersion != version || report.TargetSchemaVersion != 156 {
				t.Fatal("fork schema rejected", report, err)
			}
			seen := map[string]UserStorageMigrationTable{}
			for _, table := range report.Tables {
				seen[table.Name] = table
			}
			if !migrationHasColumn(seen["folders"], "shared_mailbox") || !migrationHasColumn(seen["folders"], "shared_role") {
				t.Fatal("shared folder columns not copied", seen["folders"])
			}
			for _, name := range []string{"message_mutations", "label_mutation_queue"} {
				if migrationHasColumn(seen[name], "action_id") {
					t.Fatal("absent action column copied", seen[name])
				}
			}
			if seen["shared_mailboxes"].Rows != 1 {
				t.Fatal("shared mailboxes not copied", seen["shared_mailboxes"])
			}
		})
	}
}
