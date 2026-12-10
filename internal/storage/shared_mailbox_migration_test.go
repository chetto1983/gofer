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

// A new database starts at 163 with everything.
func TestFreshDatabaseIsAtSchema163(t *testing.T) {
	requireSchema163(t, openStorage(t, filepath.Join(t.TempDir(), "gofer.db")))
}

// A database v0.25.0-aura.4 left, marked 156 by its shared mailboxes and
// without upstream's 156 to 161, gets the policy tables before upstream's
// 157 moves its allowed mail lists into them, then 158 to 161, which make
// the administrator roles and move the server exceptions and who the
// proxies are for into the same tables, then 162 and 163. Its shared mailboxes,
// queued changes and old settings rows stay, and opening it again, or
// running 163 again from 162, moves nothing twice.
func TestForkSchema156DatabaseMigratesTo163(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v156.sql")
	db := openStorage(t, path)
	requireSchema163(t, db)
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

	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 163`); err != nil {
		t.Fatal(err)
	}
	before := schemaShape(t, db)
	if err := migrateV162ToV163(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema163(t, db)
	requireSameShape(t, schemaShape(t, db), before)
	requireMovedForkSettings(t, policyState(t, db.Read()))
	if n := countRows(t, db, `SELECT COUNT(*) FROM schema_version WHERE version = 163`); n != 1 {
		t.Fatalf("version 163 rows = %d", n)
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
			requireSchema163(t, db)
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
// no action columns, gets upstream's 152 to 162 and, at 163, the action
// columns upstream's 151 would have added. Its shared mailboxes and queued
// changes stay, and opening it again changes nothing.
func TestForkSchema151DatabaseMigratesTo163(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	db := openStorage(t, path)
	requireSchema163(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	requireForkDataKept(t, db)

	before := schemaShape(t, db)
	if err := migrateV162ToV163(db.Write()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	again := openStorage(t, path)
	requireSameShape(t, schemaShape(t, again), before)
	if n := countRows(t, again, `SELECT COUNT(*) FROM schema_version WHERE version = 163`); n != 1 {
		t.Fatalf("version 163 rows = %d", n)
	}
}

// A database at upstream's 161 gets the shared mailboxes and keeps its
// folders, policies and administrator roles.
func TestUpstreamSchema161DatabaseMigratesTo163(t *testing.T) {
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
	requireSchema163(t, db)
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

// A database v0.25.0-aura.6 left, marked 162 by its shared mailboxes and
// without upstream's 162 service accounts, gets them at 163 and keeps its
// shared mailboxes and queued changes. Opening it again changes nothing.
func TestForkSchema162DatabaseGetsTheServiceAccounts(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v162.sql")
	db := openStorage(t, path)
	requireSchema163(t, db)
	requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
	requireForkDataKept(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	requireSameShape(t, schemaShape(t, openStorage(t, path)), freshSchemaShape(t))
}

// Running the migration twice from upstream's 162 adds everything once.
func TestMigrateV162ToV163Twice(t *testing.T) {
	db := openStorage(t, filepath.Join(t.TempDir(), "gofer.db"))
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(withoutSharedMailboxes + `; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (162)`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if err := migrateV162ToV163(db.Write()); err != nil {
			t.Fatal("run", run, err)
		}
	}
	requireSchema163(t, db)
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
			requireSchema163(t, db)
			requireSameShape(t, schemaShape(t, db), freshSchemaShape(t))
			requireForkDataKept(t, db)
			if stop.schema == "schema_fork_v156.sql" {
				requireMovedForkSettings(t, policyState(t, db.Read()))
			}
		})
	}
}

// A database left at 162 with only part of 163 in place, such as the folder
// columns without the shared tables, is completed.
func TestPartlyMigratedSchema163IsCompletedOnNextStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	want := schemaShape(t, db)
	if _, err := db.Write().Exec(`DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (162)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema163(t, db)
	requireSameShape(t, schemaShape(t, db), want)
}

// When 163 fails, Gofer doesn't start, and nothing of 163 is kept: the
// database stays at 162 without the action columns. Once the cause is gone
// the next start migrates it.
func TestFailedMigrationTo163KeepsNothingAndStopsStart(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	raw := openRaw(t, path)
	if _, err := raw.Exec(`CREATE TRIGGER interrupt_163 BEFORE INSERT ON schema_version WHEN NEW.version = 163 BEGIN SELECT RAISE(ABORT, 'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := New(path); err == nil {
		db.Close()
		t.Fatal("New() opened a database whose migration to 163 failed")
	} else if !strings.Contains(err.Error(), "migrate v162 to v163") {
		t.Fatalf("New() error = %v", err)
	}

	raw = openRaw(t, path)
	if version := rawVersion(t, raw); version != 162 {
		t.Fatalf("version after the failed migration = %d", version)
	}
	var actionColumns int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('message_mutations') WHERE name LIKE 'action_%'`).Scan(&actionColumns); err != nil || actionColumns != 0 {
		t.Fatalf("action columns kept from the failed migration = %d, %v", actionColumns, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER interrupt_163`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	requireSchema163(t, openStorage(t, path))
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
			requireSchema163(t, db)
			requireMovedForkSettings(t, policyState(t, db.Read()))
		})
	}
}

// Managed mode upgrades its central and user databases in place, without
// New(): a fork-156 central database moves its settings there, and a
// fork-156 user database reaches 163 with its guards.
func TestUpgradeStorageDatabaseMigratesForkSchema156(t *testing.T) {
	t.Run("central", func(t *testing.T) {
		path := forkDatabase(t, "schema_fork_v156.sql")
		if err := upgradeStorageDatabase(t.Context(), path, ""); err != nil {
			t.Fatal(err)
		}
		raw := openRaw(t, path)
		defer raw.Close()
		if version := rawVersion(t, raw); version != 163 {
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
		if version := rawVersion(t, raw); version != 163 {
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

// Managed mode's central and user databases v0.25.0-aura.5 and .6 left at
// 162, with shared mailboxes but no service accounts, reach 163 in place
// with both and keep their mail; the user database keeps its guards.
func TestUpgradeStorageDatabaseMigratesForkSchema162(t *testing.T) {
	upgrade := func(t *testing.T, path, owner string) *sql.DB {
		t.Helper()
		for run := 1; run <= 2; run++ {
			if err := upgradeStorageDatabase(t.Context(), path, owner); err != nil {
				t.Fatal("run", run, err)
			}
		}
		raw := openRaw(t, path)
		t.Cleanup(func() { _ = raw.Close() })
		if version := rawVersion(t, raw); version != 163 {
			t.Fatalf("version = %d", version)
		}
		for _, table := range []string{"service_accounts", "api_tokens", "shared_mailboxes", "shared_mailbox_identities"} {
			var n int
			if err := raw.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s after the upgrade = %d, %v", table, n, err)
			}
		}
		var mailbox, name string
		if err := raw.QueryRow(`SELECT f.shared_mailbox, m.custom_name FROM folders f JOIN shared_mailboxes m ON m.account_id = f.account_id AND m.email = f.shared_mailbox WHERE f.id = 'team'`).Scan(&mailbox, &name); err != nil || mailbox != "team@example.com" || name != "Team" {
			t.Fatalf("shared folder = %q %q, %v", mailbox, name, err)
		}
		for _, table := range []string{"message_mutations", "label_mutation_queue"} {
			var n int
			if err := raw.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s after the upgrade = %d, %v", table, n, err)
			}
		}
		return raw
	}
	layOut := func(t *testing.T, raw *sql.DB, steps []layoutSchemaStep, guards bool) {
		t.Helper()
		tx, err := raw.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := applyLayoutSchemaTx(t.Context(), tx, steps); err != nil {
			t.Fatal(err)
		}
		if guards {
			if err := ensureUserStoreGuards(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("central", func(t *testing.T) {
		path := forkDatabase(t, "schema_fork_v162.sql")
		raw := openRaw(t, path)
		layOut(t, raw, centralLayoutSchema, false)
		if err := raw.Close(); err != nil {
			t.Fatal(err)
		}
		upgrade(t, path, "")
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
		// alice's database, closed once bob's took the one open slot, is
		// replaced with one made as aura.6 made it from its schema.
		path := m.userPath("alice")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		schema, err := os.ReadFile(filepath.Join("testdata", "schema_fork_v162.sql"))
		if err != nil {
			t.Fatal(err)
		}
		raw := openRaw(t, path)
		execFixture(t, raw, []string{string(schema)})
		if err := initializeUserStore(t.Context(), &DB{write: raw, read: raw, path: path}, userStoreOwner{id: "alice", username: "alice", normalized: "alice", name: "Alice"}); err != nil {
			t.Fatal(err)
		}
		layOut(t, raw, userLayoutSchema, true)
		execFixture(t, raw, forkData("alice"))
		if err := raw.Close(); err != nil {
			t.Fatal(err)
		}

		raw = upgrade(t, path, "alice")
		if _, err := raw.Exec(`INSERT INTO users (id, username, username_normalized, name) VALUES ('mallory', 'mallory', 'mallory', 'Mallory')`); err == nil {
			t.Fatal("the user database's guards are gone after the upgrade")
		}
		if err := raw.Close(); err != nil {
			t.Fatal(err)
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
// to 161, an upstream database at 161 or 162, a fork one at 162 without the
// service accounts and a current one, judging each by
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
		{"upstream-162", 162, withoutSharedMailboxes + `; ` + mark(162), false, true, true},
		{"fork-162", 162, `DROP TABLE api_tokens; DROP TABLE service_accounts; ` + mark(162), true, true, true},
		{"current-163", 163, ``, true, true, true},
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
			if err != nil || report.SchemaVersion != fork.version || report.TargetSchemaVersion != 163 {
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
