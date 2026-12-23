package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A managed layout v0.28.0-aura.6 left, whose upgrade stops after its central
// database and one user's: the next start finishes the other user's, and
// every database ends whole, at the current version, with its rules'
// activity and its owner guards.
func TestManagedStorageFinishesAStoppedForkRepair(t *testing.T) {
	options, _, key := migrationCommandFixture(t)
	if _, err := storage.MigrateUserStorage(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFER_SECRET_KEY", hex.EncodeToString(key))
	path := options.DestinationPath
	files := map[string]string{"central": path}
	for _, owner := range []string{"alice", "bob"} {
		hash := sha256.Sum256([]byte(owner))
		files[owner] = filepath.Join(path+".users", hex.EncodeToString(hash[:])+".db")
	}
	open := func(name string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", files[name])
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		return db
	}
	exec := func(name string, statements ...string) {
		t.Helper()
		db := open(name)
		defer db.Close()
		for _, statement := range statements {
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(name, statement, err)
			}
		}
	}
	check := func(name string, whole bool) {
		t.Helper()
		db := open(name)
		defer db.Close()
		var version, checks, schedule, runs, guards int
		if err := db.QueryRow(`SELECT (SELECT max(version) FROM schema_version),
 (SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='mail_rule_age_checks'),
 (SELECT count(*) FROM sqlite_schema WHERE name='mail_rule_runs' AND instr(sql,'schedule')>0),
 (SELECT count(*) FROM mail_rule_runs WHERE rule_name='Lunch' AND source='arrival' AND detail='archived'),
 (SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND tbl_name='mail_rule_runs' AND name LIKE 'gofer_store_owner_%')`).Scan(&version, &checks, &schedule, &runs, &guards); err != nil {
			t.Fatal(name, err)
		}
		want := fmt.Sprint(storage.CurrentSchemaVersion, 1, 1)
		if !whole {
			want = fmt.Sprint(172, 0, 0)
		}
		if name == "central" {
			want += fmt.Sprint(" ", 0, 0)
		} else {
			want += fmt.Sprint(" ", 3, 2)
		}
		if got := fmt.Sprint(version, checks, schedule) + fmt.Sprint(" ", runs, guards); got != want {
			t.Fatalf("%s: version, checks table, activity, entries, guards = %s, want %s", name, got, want)
		}
	}

	for _, name := range []string{"central", "alice", "bob"} {
		exec(name, `DROP TABLE mail_rule_age_checks`,
			`PRAGMA writable_schema=ON`,
			`UPDATE sqlite_schema SET sql=replace(sql, ', ''schedule''', '') WHERE name='mail_rule_runs'`,
			`PRAGMA writable_schema=OFF`,
			`DELETE FROM schema_version`,
			`INSERT INTO schema_version (version) VALUES (172)`)
		if name == "central" {
			continue
		}
		exec(name, `INSERT INTO accounts (id, user_id, provider, email_address) SELECT 'old-'||user_id, user_id, 'imap', 'old@example.com' FROM gofer_user_store`)
		for range 3 {
			exec(name, `INSERT INTO mail_rule_runs (user_id, rule_name, account_id, source, status, detail)
				SELECT user_id, 'Lunch', 'old-'||user_id, 'arrival', 'applied', 'archived' FROM gofer_user_store`)
		}
		check(name, false)
	}
	exec("bob", `CREATE TABLE mail_rule_runs_v171 (x)`)
	for range 2 {
		if s, err := openManagedStorage(t.Context(), path, 1); err == nil {
			s.Close()
			t.Fatal("a store whose repair failed was opened")
		} else if !strings.Contains(err.Error(), "repair the fork's schema") {
			t.Fatal(err)
		}
		check("central", true)
		check("alice", true)
		check("bob", false)
	}
	exec("bob", `DROP TABLE mail_rule_runs_v171`)
	for range 2 {
		s, err := openManagedStorage(t.Context(), path, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, owner := range []string{"alice", "bob"} {
			lease, err := s.stores.AcquireExisting(t.Context(), owner)
			if err != nil {
				t.Fatal(owner, err)
			}
			lease.Release()
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		for name := range files {
			check(name, true)
		}
	}
}
