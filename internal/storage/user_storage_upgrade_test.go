package storage

import (
	"testing"
)

// An upgrade that rebuilds a table drops the table's owner guards, and stops
// before it puts them back when Gofer is killed right then. The next start
// finds the version current, and must still restore them.
func TestUpgradeStorageDatabaseRestoresGuardsLostByAStop(t *testing.T) {
	m := newUserStoreTestManager(t, newUserStoreTestSystem(t), UserStoreOptions{MaxOpen: 1})
	for _, owner := range []string{"alice", "bob"} { // bob's takes alice's open slot
		lease, err := m.Acquire(t.Context(), owner)
		if err != nil {
			t.Fatal(err)
		}
		lease.Release()
	}
	path := m.userPath("alice")
	guards := func() (names string) {
		t.Helper()
		db, err := openReadOnlyDB(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow(`SELECT COALESCE(group_concat(name), '') FROM (SELECT name FROM sqlite_schema WHERE type = 'trigger' AND tbl_name = 'mail_rule_runs' ORDER BY name)`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	want := guards()
	if want != "gofer_store_owner_mail_rule_runs_insert,gofer_store_owner_mail_rule_runs_update" {
		t.Fatalf("guards of a new store = %s", want)
	}
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TRIGGER gofer_store_owner_mail_rule_runs_insert; DROP TRIGGER gofer_store_owner_mail_rule_runs_update`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := upgradeStorageDatabase(t.Context(), path, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := guards(); got != want {
		t.Fatalf("guards after the next start = %q, want %q", got, want)
	}
	if finished, err := storageUpgradeFinished(path, "alice"); err != nil || !finished {
		t.Fatalf("the restored store is upgraded again at each start (%v)", err)
	}
}
