package storage

import (
	"database/sql"
	"strings"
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

// The table of the addresses kept out came with 179. A user database whose
// upgrade is stopped once 180 is marked has it without the guards that refuse
// writes, and with no user_id to be found by. The next start adds them.
func TestUpgradeStorageDatabaseGuardsANewCentralTableAfterAStop(t *testing.T) {
	m := newUserStoreTestManager(t, newUserStoreTestSystem(t), UserStoreOptions{MaxOpen: 1})
	for _, owner := range []string{"alice", "bob"} { // bob's takes alice's open slot
		lease, err := m.Acquire(t.Context(), owner)
		if err != nil {
			t.Fatal(err)
		}
		lease.Release()
	}
	path := m.userPath("alice")
	raw, err := openDB(path, writePoolOption)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec(dropNewPeopleSQL + ` DROP INDEX idx_messages_account_internet_msg_id; ALTER TABLE messages DROP COLUMN graph_mailbox;
		CREATE UNIQUE INDEX idx_messages_account_internet_msg_id ON messages(account_id, internet_message_id);
		DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (178)`); err != nil {
		t.Fatal(err)
	}
	// What upgradeStorageDatabase does first, up to the stop.
	if err := (&DB{write: raw, read: raw, path: path}).migrate(); err != nil {
		t.Fatal(err)
	}
	keepOut := func(db *sql.DB) error {
		_, err := db.Exec(`INSERT INTO mail_login_kept_out (address_normalized) VALUES ('alex@example.com')`)
		return err
	}
	if version := rawVersion(t, raw); version != 180 {
		t.Fatalf("version at the stop = %d", version)
	}
	if err := keepOut(raw); err != nil {
		t.Fatalf("the stop left the guards in place: %v", err)
	}
	if _, err := raw.Exec(`DELETE FROM mail_login_kept_out`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := upgradeStorageDatabase(t.Context(), path, "alice"); err != nil {
		t.Fatal(err)
	}
	if finished, err := storageUpgradeFinished(path, "alice"); err != nil || !finished {
		t.Fatalf("the guarded store is upgraded again at each start (%v)", err)
	}
	if raw, err = openDB(path, writePoolOption); err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := keepOut(raw); err == nil || !strings.Contains(err.Error(), "system records belong in the system database") {
		t.Fatalf("a write to the system's table after the next start: %v", err)
	}
}
