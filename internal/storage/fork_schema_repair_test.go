package storage

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A new database starts at 173 with everything.
func TestFreshDatabaseIsAtSchema173(t *testing.T) {
	requireSchema173(t, openStorage(t, filepath.Join(t.TempDir(), "gofer.db")))
}

// A database v0.25.0-aura.4 left, marked 156 by its shared mailboxes and
// without upstream's 156 to 161, gets the policy tables before upstream's
// 157 moves its allowed mail lists into them, then 158 to 161, which make
// the administrator roles and move the server exceptions and who the
// proxies are for into the same tables, then 162 to 172 and the fork's 173.
// Its shared mailboxes, queued changes and old settings rows stay, and
// opening it again, or running 173 again from 172, moves nothing twice.
func TestForkSchema156DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v156.sql")
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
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

	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 173`); err != nil {
		t.Fatal(err)
	}
	before := schemaShape(t, db.Read())
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), before)
	requireMovedForkSettings(t, policyState(t, db.Read()))
	if n := countRows(t, db, `SELECT COUNT(*) FROM schema_version WHERE version = 173`); n != 1 {
		t.Fatalf("version 173 rows = %d", n)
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
			requireSchema173(t, db)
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
// no action columns, gets upstream's 152 to 172 and, at 173, the action
// columns upstream's 151 would have added. Its shared mailboxes and queued
// changes stay, and opening it again changes nothing.
func TestForkSchema151DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")

	before := schemaShape(t, db.Read())
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	again := openStorage(t, path)
	requireSameShape(t, schemaShape(t, again.Read()), before)
	if n := countRows(t, again, `SELECT COUNT(*) FROM schema_version WHERE version = 173`); n != 1 {
		t.Fatalf("version 173 rows = %d", n)
	}
}

// A database at upstream's 161 gets the shared mailboxes and keeps its
// folders, policies and administrator roles.
func TestUpstreamSchema161DatabaseMigratesTo173(t *testing.T) {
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
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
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
// without upstream's 162 service accounts, gets them at 173 and keeps its
// shared mailboxes and queued changes. Opening it again changes nothing.
func TestForkSchema162DatabaseGetsTheServiceAccounts(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v162.sql")
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
}

// A database v0.25.0-aura.7 to .14 left, marked 163 with upstream's shared
// mailboxes and the fork's own MCP tables, gets the MCP tables of upstream's
// 164 and the flag colors of its 165. Upstream's 164 leaves the tables it
// finds, so the fork's 173 rebuilds them. Nothing is lost, the AI access
// keeps working, and opening the database again changes nothing.
func TestForkSchema163DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v163.sql")
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
	rows := mcpRows(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = openStorage(t, path)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	if again := mcpRows(t, db); !slices.Equal(again, rows) {
		t.Fatalf("AI access after a second start:\n%s\nwant:\n%s", strings.Join(again, "\n"), strings.Join(rows, "\n"))
	}
	// Back to 172, so the migration itself runs a second time.
	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 173`); err != nil {
		t.Fatal(err)
	}
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	if again := mcpRows(t, db); !slices.Equal(again, rows) {
		t.Fatalf("AI access after a second run:\n%s\nwant:\n%s", strings.Join(again, "\n"), strings.Join(rows, "\n"))
	}

	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")

	// The app the person allowed renews its access with the token it holds.
	if _, err := db.RefreshOAuthGrant(t.Context(), "refresh-secret", "c1", time.Now()); err != nil {
		t.Fatal("the app can't renew its access:", err)
	}

	// The rebuilt tables keep their links: a deleted client takes its codes
	// and grants along, and a deleted user everything.
	if _, err := db.Write().Exec(`DELETE FROM mcp_oauth_clients`); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, `SELECT (SELECT COUNT(*) FROM mcp_oauth_codes) + (SELECT COUNT(*) FROM mcp_oauth_grants) + (SELECT COUNT(*) FROM mcp_oauth_spent_refresh)`); n != 0 {
		t.Fatalf("rows left by a deleted client = %d", n)
	}
}

// A database v0.27.0-aura.1 to .10 left, marked 166 by the fork's repair
// without upstream's 166, gets upstream's 167 to 172 and the accounts with a
// stale UIDNEXT at the fork's 173, and keeps its mail and AI access. Opening
// it again, or running 173 again from 172, changes nothing.
func TestForkSchema166DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v166.sql")
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
	if err := db.MarkStaleUIDNext(t.Context(), "a1"); err != nil {
		t.Fatal(err)
	}
	rows := mcpRows(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = openStorage(t, path)
	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 173`); err != nil {
		t.Fatal(err)
	}
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	if again := mcpRows(t, db); !slices.Equal(again, rows) {
		t.Fatalf("AI access after a second run:\n%s\nwant:\n%s", strings.Join(again, "\n"), strings.Join(rows, "\n"))
	}
	if stale, err := db.HasStaleUIDNext(t.Context(), "a1"); err != nil || !stale {
		t.Fatalf("stale UIDNEXT after a second run = %v, %v", stale, err)
	}
	requireForkDataKept(t, db)
}

// A database v0.27.0-aura.11 and .12 left, marked 167 by the fork's repair
// without upstream's 167, gets upstream's 168 to 172 and the catch-all
// domains at 173, and keeps its mail and AI access. Opening it again, or
// running 173 again from 172, changes nothing.
func TestForkSchema167DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v167.sql")
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
	if err := db.SetChosenCatchAllDomainsGuarded(t.Context(), "default", "a1", []string{"example.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkStaleUIDNext(t.Context(), "a1"); err != nil {
		t.Fatal(err)
	}
	rows := mcpRows(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = openStorage(t, path)
	requireSchema173(t, db)
	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 173`); err != nil {
		t.Fatal(err)
	}
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	if again := mcpRows(t, db); !slices.Equal(again, rows) {
		t.Fatalf("AI access after a second run:\n%s\nwant:\n%s", strings.Join(again, "\n"), strings.Join(rows, "\n"))
	}
	if domains, err := db.ChosenCatchAllDomains(t.Context(), "default", "a1"); err != nil || !slices.Equal(domains, []string{"example.com"}) {
		t.Fatalf("catch-all domains after a second run = %v, %v", domains, err)
	}
	if stale, err := db.HasStaleUIDNext(t.Context(), "a1"); err != nil || !stale {
		t.Fatalf("stale UIDNEXT after a second run = %v, %v", stale, err)
	}
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
}

// A database v0.27.0-aura.13 left, marked 168 by the fork's repair without
// upstream's 168, gets upstream's 169 to 172 and, at the fork's 173, how
// much mail is kept on disk and the downloads that failed. It keeps its mail,
// its AI access, its catch-all domains and its stale UIDNEXT marks, and the
// account's and folder's choice of kept mail hold. Opening it again, or
// running 173 again from 172, changes nothing.
func TestForkSchema168DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v168.sql")
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
	ctx := t.Context()
	if err := db.SetChosenCatchAllDomainsGuarded(ctx, "default", "a1", []string{"example.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkStaleUIDNext(ctx, "a1"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountKeepMailGuarded(ctx, "default", "a1", KeepMailChange{Level: new(models.KeepContentAll)}, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.SetFolderKeepContent(ctx, "default", "a1", "own", models.FolderKeepContentOff); err != nil {
		t.Fatal(err)
	}
	rows := mcpRows(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = openStorage(t, path)
	requireSchema173(t, db)
	if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 173`); err != nil {
		t.Fatal(err)
	}
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	if again := mcpRows(t, db); !slices.Equal(again, rows) {
		t.Fatalf("AI access after a second run:\n%s\nwant:\n%s", strings.Join(again, "\n"), strings.Join(rows, "\n"))
	}
	if level, err := db.AccountKeepContent(ctx, "default", "a1"); err != nil || level != models.KeepContentAll {
		t.Fatalf("account's kept mail after a second run = %q, %v", level, err)
	}
	if choice, err := db.FolderKeepContent(ctx, "default", "own"); err != nil || choice != models.FolderKeepContentOff {
		t.Fatalf("folder's kept mail after a second run = %q, %v", choice, err)
	}
	if domains, err := db.ChosenCatchAllDomains(ctx, "default", "a1"); err != nil || !slices.Equal(domains, []string{"example.com"}) {
		t.Fatalf("catch-all domains after a second run = %v, %v", domains, err)
	}
	if stale, err := db.HasStaleUIDNext(ctx, "a1"); err != nil || !stale {
		t.Fatalf("stale UIDNEXT after a second run = %v, %v", stale, err)
	}
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
}

// When 173 fails on a database the fork marked 167, 168, 171 or 172, Gofer
// doesn't start and nothing of 173 is kept: the database stays at 172,
// which ran before it, without what only the fork's repair adds there, and
// with its AI access. Once the cause is gone the next start migrates it.
func TestFailedMigrationOfForkSchema167To172KeepsNothingAndStopsStart(t *testing.T) {
	for _, fork := range []struct {
		schemaFile string
		// absent counts what only the fork's 173 adds to such a database.
		absent []string
	}{
		{"schema_fork_v167.sql", []string{`SELECT COUNT(*) FROM sqlite_schema WHERE name = 'account_catch_all_domains'`}},
		{"schema_fork_v168.sql", []string{
			`SELECT COUNT(*) FROM sqlite_schema WHERE name = 'kept_content_failures'`,
			`SELECT COUNT(*) FROM pragma_table_info('accounts') WHERE name = 'keep_content'`,
			`SELECT COUNT(*) FROM pragma_table_info('folders') WHERE name = 'keep_content'`,
		}},
		{"schema_fork_v171.sql", []string{
			`SELECT COUNT(*) FROM sqlite_schema WHERE name = 'opened_messages'`,
			`SELECT COUNT(*) FROM pragma_table_info('accounts') WHERE name = 'keep_opened'`,
		}},
		{"schema_fork_v172.sql", []string{
			`SELECT COUNT(*) FROM sqlite_schema WHERE name = 'mail_rule_age_checks'`,
			`SELECT COUNT(*) FROM sqlite_schema WHERE name = 'mail_rule_runs' AND instr(sql, 'schedule') > 0`,
		}},
	} {
		t.Run(fork.schemaFile, func(t *testing.T) {
			path := forkDatabase(t, fork.schemaFile)
			raw := openRaw(t, path)
			execFixture(t, raw, []string{`CREATE TRIGGER interrupt BEFORE INSERT ON schema_version WHEN NEW.version = 173 BEGIN SELECT RAISE(ABORT, 'interrupted'); END`})
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			if db, err := New(path); err == nil {
				db.Close()
				t.Fatal("New() opened a database whose migration to 173 failed")
			} else if !strings.Contains(err.Error(), "migrate v172 to v173") {
				t.Fatalf("New() error = %v", err)
			}

			raw = openRaw(t, path)
			if version := rawVersion(t, raw); version != 172 {
				t.Fatalf("version after the failed migration = %d", version)
			}
			for _, query := range fork.absent {
				var n int
				if err := raw.QueryRow(query).Scan(&n); err != nil || n != 0 {
					t.Fatalf("%s after the failed migration = %d, %v", query, n, err)
				}
			}
			var tokens int
			if err := raw.QueryRow(`SELECT COUNT(*) FROM mcp_tokens`).Scan(&tokens); err != nil || tokens != 3 {
				t.Fatalf("tokens after the failed migration = %d, %v", tokens, err)
			}
			execFixture(t, raw, []string{`DROP TRIGGER interrupt`})
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db := openStorage(t, path)
			requireSchema173(t, db)
			requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
			requireForkDataKept(t, db)
			requireForkMCPDataKept(t, db, "default")
		})
	}
}

// A database v0.28.0-aura.1 to .5 left, marked 171 by the fork's repair
// without upstream's 171, gets how long opened mail stays on disk at the
// fork's 173, with the mail already on disk dated, and keeps its mail and AI
// access. Running 173 again on a database that has the dates, as upstream's
// 171 leaves one, dates nothing again.
func TestForkSchema171DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v171.sql")
	raw := openRaw(t, path)
	execFixture(t, raw, []string{`UPDATE messages SET body_text_path = '/files/1/body.txt' WHERE id = 1`})
	if version := rawVersion(t, raw); version != 171 {
		t.Fatalf("fixture version = %d", version)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
	if choice, err := db.AccountKeepOpened(t.Context(), "default", "a1"); err != nil || choice != models.KeepOpenedAlways {
		t.Fatalf("upgraded account keeps opened mail %q (%v), want always", choice, err)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM opened_messages WHERE message_id = 1 AND account_id = 'a1' AND found = 0`); n != 1 {
		t.Fatalf("dated mail on disk = %d, want 1", n)
	}
	for _, statement := range []string{`DELETE FROM opened_messages`, `DELETE FROM schema_version WHERE version = 173`} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, db)
	if n := countRows(t, db, `SELECT COUNT(*) FROM opened_messages`); n != 0 {
		t.Fatalf("mail dated again = %d", n)
	}
}

// A database v0.28.0-aura.6 left, marked 172 by the fork's repair without
// upstream's 172, gets the daily check of old mail at the fork's 173: the
// rules' activity keeps its entries and takes a check's. Running 173 again on
// a database that has them, as upstream's 172 leaves one, keeps the checks
// and the activity.
func TestForkSchema172DatabaseMigratesTo173(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v172.sql")
	raw := openRaw(t, path)
	if version := rawVersion(t, raw); version != 172 {
		t.Fatalf("fixture version = %d", version)
	}
	execFixture(t, raw, []string{
		`INSERT INTO mail_rule_runs (id, user_id, rule_id, rule_name, account_id, message_id, subject, from_email, source, status, detail)
			VALUES (7, 'default', 'r1', 'Lunch', 'a1', 1, 'Lunch on Friday?', 'casey@example.com', 'arrival', 'applied', 'archived')`,
		`UPDATE accounts SET keep_opened = 'days:30' WHERE id = 'a1'`,
	})
	const check = `INSERT INTO mail_rule_runs (user_id, account_id, source, status) VALUES ('default', 'a1', 'schedule', 'applied')`
	if _, err := raw.Exec(check); err == nil {
		t.Fatal("the fixture's activity already takes a daily check")
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	const keptEntry = `SELECT COUNT(*) FROM mail_rule_runs WHERE id = 7 AND user_id = 'default' AND rule_id = 'r1' AND rule_name = 'Lunch' AND account_id = 'a1'
		AND message_id = 1 AND subject = 'Lunch on Friday?' AND from_email = 'casey@example.com' AND source = 'arrival' AND status = 'applied' AND detail = 'archived'`
	db := openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	requireForkDataKept(t, db)
	requireForkMCPDataKept(t, db, "default")
	if n := countRows(t, db, keptEntry); n != 1 {
		t.Fatalf("activity kept = %d, want 1", n)
	}
	execFixture(t, db.Write(), []string{
		check,
		`INSERT INTO mail_rule_age_checks (account_id, checked_at) VALUES ('a1', '2026-12-02 10:00:00')`,
		`DELETE FROM schema_version WHERE version = 173`,
	})
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
	for _, query := range []string{
		keptEntry,
		`SELECT COUNT(*) FROM mail_rule_runs WHERE source = 'schedule'`,
		`SELECT COUNT(*) FROM mail_rule_age_checks WHERE account_id = 'a1'`,
		`SELECT COUNT(*) FROM accounts WHERE id = 'a1' AND keep_opened = 'days:30'`,
	} {
		if n := countRows(t, db, query); n != 1 {
			t.Fatalf("%s = %d after a second run, want 1", query, n)
		}
	}
}

// mcpRows lists the rows of the MCP tables, whole.
func mcpRows(t *testing.T, db *DB) []string {
	t.Helper()
	var all []string
	for _, query := range []string{
		`SELECT 'token|' || id || '|' || user_id || '|' || name || '|' || token_hash || '|' || hint || '|' || scopes || '|' || kind || '|' || client_id || '|' || grant_id || '|' || mailboxes || '|' || auth_version || '|' || created_at || '|' || COALESCE(expires_at, '') || '|' || COALESCE(last_used_at, '') || '|' || COALESCE(revoked_at, '') FROM mcp_tokens ORDER BY id`,
		`SELECT 'client|' || id || '|' || name || '|' || redirect_uris || '|' || created_at FROM mcp_oauth_clients ORDER BY id`,
		`SELECT 'code|' || code_hash || '|' || client_id || '|' || user_id || '|' || redirect_uri || '|' || scopes || '|' || code_challenge || '|' || resource || '|' || expires_at || '|' || COALESCE(used_at, '') || '|' || grant_id || '|' || mailboxes || '|' || auth_version FROM mcp_oauth_codes ORDER BY code_hash`,
		`SELECT 'grant|' || id || '|' || client_id || '|' || user_id || '|' || scopes || '|' || mailboxes || '|' || auth_version || '|' || refresh_hash || '|' || refresh_expires_at || '|' || created_at || '|' || COALESCE(last_used_at, '') || '|' || COALESCE(revoked_at, '') FROM mcp_oauth_grants ORDER BY id`,
		`SELECT 'spent|' || refresh_hash || '|' || grant_id FROM mcp_oauth_spent_refresh ORDER BY refresh_hash`,
	} {
		rows, err := db.Read().Query(query)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			all = append(all, row)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// A database upstream's own migrations left at 162 to 172 reaches 173 with
// its folders, its shared mailboxes and its AI access as they were, opened
// twice. One at 172 differs in nothing but the number.
func TestUpstreamSchemasMigrateTo173(t *testing.T) {
	access := []string{
		`INSERT INTO mcp_oauth_clients (id, name, redirect_uris) VALUES ('c1', 'Notes app', 'https://notes.example.com/callback')`,
		`INSERT INTO mcp_oauth_grants (id, client_id, user_id, auth_version, refresh_hash, refresh_expires_at) VALUES ('g1', 'c1', 'alex', 2, 'refresh-1', '2126-12-01 10:00:00')`,
		`INSERT INTO mcp_oauth_spent_refresh (refresh_hash, grant_id, spent_at) VALUES ('refresh-0', 'g1', '2026-12-01 10:00:00')`,
		`INSERT INTO mcp_oauth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, expires_at, auth_version) VALUES ('code-1', 'c1', 'alex', 'https://notes.example.com/callback', 'challenge', '2126-12-01 10:00:00', 2)`,
		// Made before the last password change, which ended it.
		`INSERT INTO mcp_tokens (id, user_id, name, token_hash, hint, auth_version) VALUES ('t1', 'alex', 'Laptop', 'token-1', 'wxyz', 1)`,
	}
	for _, from := range []struct {
		version int
		shape   string
		shared  bool
		access  bool
	}{
		{162, withoutKeptContent + `; ` + withoutCatchAllDomains + `; ` + withoutStaleUIDNext + `; ` + withoutFlagColors + `; ` + withoutMCPTables + `; ` + withoutSharedMailboxes, false, false},
		{163, withoutKeptContent + `; ` + withoutCatchAllDomains + `; ` + withoutStaleUIDNext + `; ` + withoutFlagColors + `; ` + withoutMCPTables, true, false},
		{164, withoutKeptContent + `; ` + withoutCatchAllDomains + `; ` + withoutStaleUIDNext + `; ` + withoutFlagColors, true, true},
		{165, withoutKeptContent + `; ` + withoutCatchAllDomains + `; ` + withoutStaleUIDNext, true, true},
		{166, withoutKeptContent + `; ` + withoutCatchAllDomains, true, true},
		{167, withoutKeptContent, true, true},
		{168, withoutOpenedDates + `; DROP TABLE folder_keep_content_presets; DROP TABLE kept_ahead_messages`, true, true},
		{169, withoutOpenedDates + `; DROP TABLE folder_keep_content_presets`, true, true},
		{170, withoutOpenedDates, true, true},
		{171, withoutAgeChecks, true, true},
		{172, ``, true, true},
	} {
		t.Run(fmt.Sprint(from.version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "gofer.db")
			db := openStorage(t, path)
			statements := []string{
				`INSERT INTO users (id, username, username_normalized, name, auth_version) VALUES ('alex', 'alex', 'alex', 'Alex', 2)`,
				`INSERT INTO accounts (id, user_id, email_address) VALUES ('a1', 'alex', 'alex@example.com')`,
				`INSERT INTO folders (id, account_id, name, role) VALUES ('f1', 'a1', 'INBOX', 'inbox')`,
				`INSERT INTO service_accounts (user_id, description, created_at) VALUES ('alex', 'Backups', CURRENT_TIMESTAMP)`,
			}
			if from.shared {
				statements = append(statements,
					`INSERT INTO shared_mailboxes (account_id, email, custom_name) VALUES ('a1', 'team@example.com', 'Team')`,
					`INSERT INTO shared_mailbox_identities (identity_id, account_id, mailbox_email) VALUES ('i1', 'a1', 'team@example.com')`)
			}
			if from.access {
				statements = append(statements, access...)
			}
			raw := db.Write()
			execFixture(t, raw, append(statements, from.shape+`; `+markSchema(from.version)))
			var before []string
			if from.access {
				before = mcpRows(t, db)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			for start := 1; start <= 2; start++ {
				db := openStorage(t, path)
				requireSchema173(t, db)
				requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
				if after := mcpRows(t, db); !slices.Equal(after, before) {
					t.Fatalf("start %d: AI access:\n%s\nwant:\n%s", start, strings.Join(after, "\n"), strings.Join(before, "\n"))
				}
				want := 0
				if from.shared {
					want = 1
				}
				for _, table := range []string{"shared_mailboxes", "shared_mailbox_identities"} {
					if n := countRows(t, db, `SELECT COUNT(*) FROM `+table); n != want {
						t.Fatalf("start %d: %s = %d, want %d", start, table, n, want)
					}
				}
				for _, table := range []string{"accounts", "folders", "service_accounts"} {
					if n := countRows(t, db, `SELECT COUNT(*) FROM `+table); n != 1 {
						t.Fatalf("start %d: %s = %d, want 1", start, table, n)
					}
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// A fork database that upstream's Gofer opened reached 165 without what the
// fork's numbers skipped: the MCP tables without auth_version, and for one
// marked 162 no service accounts. The fork's 173 repairs it, after upstream's
// 166 to 172, which could not.
func TestForkDatabaseUpstreamMarked165IsRepaired(t *testing.T) {
	for schemaFile, steps := range map[string][]func(*sql.DB) error{
		"schema_fork_v162.sql": {migrateV162ToV163, migrateV163ToV164, migrateV164ToV165},
		"schema_fork_v163.sql": {migrateV163ToV164, migrateV164ToV165},
	} {
		t.Run(schemaFile, func(t *testing.T) {
			path := forkDatabase(t, schemaFile)
			raw := openRaw(t, path)
			for _, migrate := range steps {
				if err := migrate(raw); err != nil {
					t.Fatal(err)
				}
			}
			if version := rawVersion(t, raw); version != 165 {
				t.Fatalf("version = %d", version)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db := openStorage(t, path)
			requireSchema173(t, db)
			requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
			requireForkDataKept(t, db)
			requireForkMCPDataKept(t, db, "default")
		})
	}
}

// When a step after the fork's 163 fails, Gofer doesn't start and that step
// keeps nothing: the version and the AI access stay as the step before left
// them. The next start finishes the upgrade with every row.
func TestFailedUpgradeOfForkSchema163KeepsTheAIAccess(t *testing.T) {
	for _, fail := range []int{164, 165, 166, 167, 168, 169, 170, 171, 172, 173} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			path := forkDatabase(t, "schema_fork_v163.sql")
			raw := openRaw(t, path)
			before := schemaShape(t, raw)
			execFixture(t, raw, []string{fmt.Sprintf(`CREATE TRIGGER interrupt BEFORE INSERT ON schema_version WHEN NEW.version = %d BEGIN SELECT RAISE(ABORT, 'interrupted'); END`, fail)})
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			if db, err := New(path); err == nil {
				db.Close()
				t.Fatalf("New() opened a database whose migration to %d failed", fail)
			} else if want := fmt.Sprintf("migrate v%d to v%d", fail-1, fail); !strings.Contains(err.Error(), want) {
				t.Fatalf("New() error = %v, want %q", err, want)
			}

			raw = openRaw(t, path)
			if version := rawVersion(t, raw); version != fail-1 {
				t.Fatalf("version after the failed migration = %d", version)
			}
			for _, item := range before {
				if strings.HasPrefix(item, "table mcp_") && !slices.Contains(schemaShape(t, raw), item) {
					t.Fatalf("the failed migration changed %s", item)
				}
			}
			var tokens, grants, left int
			if err := raw.QueryRow(`SELECT (SELECT COUNT(*) FROM mcp_tokens), (SELECT COUNT(*) FROM mcp_oauth_grants), (SELECT COUNT(*) FROM sqlite_schema WHERE name LIKE '%before_166')`).Scan(&tokens, &grants, &left); err != nil || tokens != 3 || grants != 1 || left != 0 {
				t.Fatalf("after the failed migration: tokens %d, grants %d, leftover tables %d, %v", tokens, grants, left, err)
			}
			execFixture(t, raw, []string{`DROP TRIGGER interrupt`})
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			db := openStorage(t, path)
			requireSchema173(t, db)
			requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
			requireForkDataKept(t, db)
			requireForkMCPDataKept(t, db, "default")
		})
	}
}

// Converting a shared fork database to one per user copies its AI access to
// the central database, each row with its user's auth_version, and gives the
// users' databases none.
func TestUserStorageCopyGivesForkMCPRowsTheirUsersAuthVersion(t *testing.T) {
	source := sharedMigrationFixture(t)
	migrationFixtureSQL(t, source, `UPDATE users SET auth_version=3 WHERE id='alice'`)
	migrationFixtureSQL(t, source, asForkSchema163)
	execFixture(t, source.Write(), forkMCPData("alice"))
	report := migrationCopyReport(t, source)
	if report.SchemaVersion != 163 {
		t.Fatalf("source schema = %d", report.SchemaVersion)
	}
	central := migrationCopyDestination(t, "")
	if err := copyUserStorageMigrationRows(t.Context(), source.Path(), central, report, ""); err != nil {
		t.Fatal(err)
	}
	requireForkMCPDataKept(t, central, "alice")
	if n := countRows(t, central, `SELECT COUNT(*) FROM mcp_tokens WHERE auth_version = 3`); n != 3 {
		t.Fatalf("tokens with the user's auth_version = %d", n)
	}
	owned := migrationCopyDestination(t, "alice")
	if err := copyUserStorageMigrationRows(t.Context(), source.Path(), owned, report, "alice"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, owned, `SELECT (SELECT COUNT(*) FROM mcp_tokens) + (SELECT COUNT(*) FROM mcp_oauth_grants)`); n != 0 {
		t.Fatalf("AI access in a user's database = %d", n)
	}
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
			requireSchema173(t, db)
			requireSameShape(t, schemaShape(t, db.Read()), freshSchemaShape(t))
			requireForkDataKept(t, db)
			requireForkMCPDataKept(t, db, "default")
			if stop.schema == "schema_fork_v156.sql" {
				requireMovedForkSettings(t, policyState(t, db.Read()))
			}
		})
	}
}

// A database left at 162 with only part of upstream's 163 in place, such as the folder
// columns without the shared tables, is completed.
func TestPartlyMigratedSchema163IsCompletedOnNextStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db := openStorage(t, path)
	want := schemaShape(t, db.Read())
	if _, err := db.Write().Exec(`DROP TABLE shared_mailbox_identities; DROP TABLE shared_mailboxes; DROP INDEX idx_folders_shared_mailbox; DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (162)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStorage(t, path)
	requireSchema173(t, db)
	requireSameShape(t, schemaShape(t, db.Read()), want)
}

// When 173 fails, Gofer doesn't start, and nothing of 173 is kept: the
// database stays at upstream's 172 without the action columns. Once the cause
// is gone the next start migrates it.
func TestFailedMigrationTo173KeepsNothingAndStopsStart(t *testing.T) {
	path := forkDatabase(t, "schema_fork_v151.sql")
	raw := openRaw(t, path)
	if _, err := raw.Exec(`CREATE TRIGGER interrupt_173 BEFORE INSERT ON schema_version WHEN NEW.version = 173 BEGIN SELECT RAISE(ABORT, 'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := New(path); err == nil {
		db.Close()
		t.Fatal("New() opened a database whose migration to 173 failed")
	} else if !strings.Contains(err.Error(), "migrate v172 to v173") {
		t.Fatalf("New() error = %v", err)
	}

	raw = openRaw(t, path)
	if version := rawVersion(t, raw); version != 172 {
		t.Fatalf("version after the failed migration = %d", version)
	}
	var actionColumns int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('message_mutations') WHERE name LIKE 'action_%'`).Scan(&actionColumns); err != nil || actionColumns != 0 {
		t.Fatalf("action columns kept from the failed migration = %d, %v", actionColumns, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER interrupt_173`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	requireSchema173(t, openStorage(t, path))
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
			requireSchema173(t, db)
			requireMovedForkSettings(t, policyState(t, db.Read()))
		})
	}
}

// Managed mode upgrades its central and user databases in place, without
// New(): a fork-156 central database moves its settings there, and a
// fork-156 user database reaches 173 with its guards.
func TestUpgradeStorageDatabaseMigratesForkSchema156(t *testing.T) {
	t.Run("central", func(t *testing.T) {
		path := forkDatabase(t, "schema_fork_v156.sql")
		if err := upgradeStorageDatabase(t.Context(), path, ""); err != nil {
			t.Fatal(err)
		}
		raw := openRaw(t, path)
		defer raw.Close()
		if version := rawVersion(t, raw); version != 173 {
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
		if version := rawVersion(t, raw); version != 173 {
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
// 162, with shared mailboxes but no service accounts, and those .7 to .14
// left at 163, those v0.27.0-aura.1 to .10 left at 166, those .11 and .12
// left at 167, those .13 left at 168, those v0.28.0-aura.1 to .5 left at 171 and
// those .6 left at 172, reach 173 in place and keep their mail, and the
// central one its AI access. Both end with the schema of a new layout's, and
// the user database keeps its guards.
func TestUpgradeStorageDatabaseMigratesForkSchema162To172(t *testing.T) {
	upgrade := func(t *testing.T, path, owner string) *sql.DB {
		t.Helper()
		for run := 1; run <= 2; run++ {
			if err := upgradeStorageDatabase(t.Context(), path, owner); err != nil {
				t.Fatal("run", run, err)
			}
		}
		raw := openRaw(t, path)
		t.Cleanup(func() { _ = raw.Close() })
		if version := rawVersion(t, raw); version != 173 {
			t.Fatalf("version = %d", version)
		}
		for _, table := range []string{"service_accounts", "api_tokens", "shared_mailboxes", "shared_mailbox_identities", "mcp_oauth_spent_refresh"} {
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

	for _, schemaFile := range []string{"schema_fork_v162.sql", "schema_fork_v163.sql", "schema_fork_v166.sql", "schema_fork_v167.sql", "schema_fork_v168.sql", "schema_fork_v171.sql", "schema_fork_v172.sql"} {
		t.Run(schemaFile+"/central", func(t *testing.T) {
			path := forkDatabase(t, schemaFile)
			raw := openRaw(t, path)
			layOut(t, raw, centralLayoutSchema, false)
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			raw = upgrade(t, path, "")
			requireForkMCPDataKept(t, &DB{write: raw, read: raw, path: path}, "default")
			fresh := openRaw(t, freshPath(t))
			defer fresh.Close()
			layOut(t, fresh, centralLayoutSchema, false)
			requireSameShape(t, schemaShape(t, raw), schemaShape(t, fresh))
		})
		t.Run(schemaFile+"/user", func(t *testing.T) {
			m := newUserStoreTestManager(t, newUserStoreTestSystem(t), UserStoreOptions{MaxOpen: 1})
			for _, owner := range []string{"alice", "bob"} {
				lease, err := m.Acquire(t.Context(), owner)
				if err != nil {
					t.Fatal(err)
				}
				lease.Release()
			}
			current := openRaw(t, m.userPath("bob"))
			defer current.Close()
			want := schemaShape(t, current)
			// alice's database, closed once bob's took the one open slot, is
			// replaced with one made as the fork's build made it from its schema.
			path := m.userPath("alice")
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			schema, err := os.ReadFile(filepath.Join("testdata", schemaFile))
			if err != nil {
				t.Fatal(err)
			}
			raw := openRaw(t, path)
			execFixture(t, raw, []string{string(schema), forkMCPTablesSQL})
			if err := initializeUserStore(t.Context(), &DB{write: raw, read: raw, path: path}, userStoreOwner{id: "alice", username: "alice", normalized: "alice", name: "Alice"}); err != nil {
				t.Fatal(err)
			}
			layOut(t, raw, userLayoutSchema, true)
			execFixture(t, raw, forkData("alice"))
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}

			raw = upgrade(t, path, "alice")
			requireSameShape(t, schemaShape(t, raw), want)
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
}

// The per-user storage migration accepts a fork database at 151, one whose
// upgrade stopped at 153, one at 156 and one at 156 that reached any of 157
// to 161, an upstream database at 161 to 172, a fork one at 162 without the
// service accounts, at 163, at 166, at 167 or at 168, one of them stopped at
// 164 or 165, one at 166 stopped at upstream's 167, one at 168 stopped at
// upstream's 169 or 170, one at 171, one of those stopped at upstream's 172,
// one at 172, and a current one, judging each by the columns and tables it
// holds: it copies the shared mailboxes where there are some and leaves what
// is absent to its defaults.
func TestUserStorageMigrationPreflightAcceptsForkSchemas(t *testing.T) {
	const upstream162 = withoutFlagColors + `; ` + withoutMCPTables + `; ` + withoutSharedMailboxes
	for _, fork := range []struct {
		name     string
		version  int
		shape    string
		shared   bool
		actions  bool
		policies bool
		// mcp says the MCP tables have upstream's auth_version.
		mcp bool
	}{
		{"fork-151", 151, asForkSchema151, true, false, false, false},
		{"fork-153", 153, asForkSchema151 + `; ` + mailRuleTagsTableSQL + `; ` + markSchema(153), true, false, false, false},
		{"fork-156", 156, asForkSchema156, true, true, false, false},
		{"fork-156-at-157", 157, asForkSchema162 + `; ` + withoutAdminRoles + `; DROP TABLE user_health; ` + markSchema(157), true, true, true, false},
		{"fork-156-at-158", 158, asForkSchema162 + `; ` + withoutAdminRoles + `; ` + markSchema(158), true, true, true, false},
		{"fork-156-at-159", 159, asForkSchema162 + `; ` + markSchema(159), true, true, true, false},
		{"fork-156-at-160", 160, asForkSchema162 + `; ` + markSchema(160), true, true, true, false},
		{"fork-156-at-161", 161, asForkSchema162 + `; ` + markSchema(161), true, true, true, false},
		{"upstream-161", 161, upstream162 + `; DROP TABLE api_tokens; DROP TABLE service_accounts; ` + markSchema(161), false, true, true, false},
		{"upstream-162", 162, upstream162 + `; ` + markSchema(162), false, true, true, false},
		{"upstream-163", 163, withoutFlagColors + `; ` + withoutMCPTables + `; ` + markSchema(163), true, true, true, false},
		{"upstream-164", 164, withoutFlagColors + `; ` + markSchema(164), true, true, true, true},
		{"upstream-165", 165, withoutStaleUIDNext + `; ` + markSchema(165), true, true, true, true},
		{"upstream-166", 166, withoutCatchAllDomains + `; ` + markSchema(166), true, true, true, true},
		{"upstream-167", 167, withoutKeptContent + `; ` + markSchema(167), true, true, true, true},
		{"upstream-168", 168, withoutOpenedDates + `; DROP TABLE folder_keep_content_presets; DROP TABLE kept_ahead_messages; ` + markSchema(168), true, true, true, true},
		{"upstream-169", 169, withoutOpenedDates + `; DROP TABLE folder_keep_content_presets; ` + markSchema(169), true, true, true, true},
		{"upstream-170", 170, withoutOpenedDates + `; ` + markSchema(170), true, true, true, true},
		{"fork-162", 162, asForkSchema162, true, true, true, false},
		{"fork-163", 163, asForkSchema163, true, true, true, false},
		{"fork-162-at-164", 164, asForkSchema162 + `; ` + mcpTablesSQL + `; ` + markSchema(164), true, true, true, false},
		{"fork-163-at-164", 164, asForkSchema163 + `; ` + mcpTablesSQL + `; ` + markSchema(164), true, true, true, false},
		{"fork-163-at-165", 165, asForkSchema163 + `; ` + mcpTablesSQL + `; ALTER TABLE message_mutations ADD COLUMN target_flag_color INTEGER NOT NULL DEFAULT 0; ALTER TABLE message_mutations ADD COLUMN target_flag_copy TEXT NOT NULL DEFAULT ''; ` + markSchema(165), true, true, true, false},
		{"fork-166", 166, asForkSchema166, true, true, true, true},
		{"fork-166-at-167", 167, asForkSchema166 + `; ` + accountCatchAllDomainsTableSQL + `; ` + markSchema(167), true, true, true, true},
		{"fork-167", 167, asForkSchema167, true, true, true, true},
		{"fork-168", 168, asForkSchema168, true, true, true, true},
		{"fork-168-at-169", 169, withoutKeepContent168 + `; DROP TABLE folder_keep_content_presets; ` + markSchema(169), true, true, true, true},
		{"fork-168-at-170", 170, withoutKeepContent168 + `; ` + markSchema(170), true, true, true, true},
		{"upstream-171", 171, withoutAgeChecks + `; ` + markSchema(171), true, true, true, true},
		{"upstream-172", 172, markSchema(172), true, true, true, true},
		{"fork-171", 171, asForkSchema171, true, true, true, true},
		{"fork-171-at-172", 172, withoutKeepOpened + `; ` + markSchema(172), true, true, true, true},
		{"fork-172", 172, asForkSchema172, true, true, true, true},
		{"current-173", 173, ``, true, true, true, true},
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
			if err != nil || report.SchemaVersion != fork.version || report.TargetSchemaVersion != 173 {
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
			for _, name := range []string{"mcp_tokens", "mcp_oauth_codes", "mcp_oauth_grants"} {
				if migrationHasColumn(seen[name], "auth_version") != fork.mcp {
					t.Fatal("AI access columns misreported", seen[name])
				}
			}
			// The shapes that lack the kept mail columns lack the failed
			// downloads' table too.
			kept := !strings.Contains(fork.shape, "accounts DROP COLUMN keep_content")
			for _, name := range []string{"accounts", "folders"} {
				if migrationHasColumn(seen[name], "keep_content") != kept {
					t.Fatal("kept mail column misreported", seen[name])
				}
			}
			if _, ok := seen["kept_content_failures"]; ok != kept {
				t.Fatal("failed downloads misreported", seen["kept_content_failures"])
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
