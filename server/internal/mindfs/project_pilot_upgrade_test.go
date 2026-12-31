package mindfs

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// The fallback is a pre-switch snapshot, usable only before accepting new
// effects. Never overwrite a live database or reactivate a revoked lease.
func TestProjectPilotUpgradeRollback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func(name string) *sql.DB {
		db, err := sql.Open("sqlite", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { db.Close() })
		return db
	}
	db := open("source.db")
	const legacy = `CREATE TABLE tasks(root_id TEXT,id TEXT,archived_at TEXT DEFAULT '');
 INSERT INTO tasks(root_id,id) VALUES('r','a'),('r','b');
 CREATE TABLE project_pilot_registration(root_id TEXT PRIMARY KEY,actor_id TEXT NOT NULL,project_id TEXT NOT NULL,root_instance TEXT NOT NULL,task_id TEXT NOT NULL,binding_revision INTEGER NOT NULL,generation INTEGER NOT NULL,expires_ns INTEGER NOT NULL,revoked INTEGER NOT NULL DEFAULT 0);
 CREATE TRIGGER project_pilot_release_on_archive AFTER UPDATE OF archived_at ON tasks WHEN NEW.archived_at<>'' AND OLD.archived_at='' BEGIN UPDATE project_pilot_registration SET revoked=1 WHERE root_id=NEW.root_id AND task_id=NEW.id; END;
 CREATE TABLE evidence(id TEXT PRIMARY KEY,body TEXT);
 INSERT INTO evidence VALUES('delivery','keep'),('approval','waiting'),('event','processed');`
	if _, err := db.Exec(legacy); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Add(time.Hour).UnixNano()
	if _, err := db.Exec("INSERT INTO project_pilot_registration VALUES('r','owner','p','i','a',1,2,?,0)", expiry); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("VACUUM INTO ?", filepath.Join(dir, "rollback.db")); err != nil {
		t.Fatal(err)
	}
	check := func(db *sql.DB, pk int) {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM evidence WHERE (id,body) IN (('delivery','keep'),('approval','waiting'),('event','processed'))").Scan(&n); err != nil || n != 3 {
			t.Fatalf("lost evidence %d %v", n, err)
		}
		if err := db.QueryRow("SELECT pk FROM pragma_table_info('project_pilot_registration') WHERE name='task_id'").Scan(&n); err != nil || n != pk {
			t.Fatalf("layout %d want %d %v", n, pk, err)
		}
		var token int64
		if err := db.QueryRow("SELECT expires_ns FROM project_pilot_registration WHERE root_id='r' AND task_id='a' AND generation=2 AND revoked=0").Scan(&token); err != nil || token != expiry {
			t.Fatalf("changed lease %d %v", token, err)
		}
	}
	check(db, 0)
	for range 2 {
		if err := ensurePilotRegistration(ctx, db); err != nil {
			t.Fatal(err)
		}
		check(db, 2)
	}
	rollback := open("rollback.db")
	check(rollback, 0)
	if err := ensurePilotRegistration(ctx, rollback); err != nil {
		t.Fatal(err)
	}
	check(rollback, 2)
	store := &TaskStore{db: rollback}
	lease, ok, err := readPilotRegistration(ctx, store, "r", "a")
	if err != nil || !ok || lease == nil {
		t.Fatal(err)
	}
	lease.TaskID = "b"
	if err := registerPilot(ctx, store, lease); err != nil {
		t.Fatal(err)
	}
	if _, err := rollback.Exec("UPDATE tasks SET archived_at='done' WHERE id='a'"); err != nil {
		t.Fatal(err)
	}
	a, exists, err := readPilotRegistration(ctx, store, "r", "a")
	if err != nil || !exists || a != nil {
		t.Fatalf("old registration not revoked %v %v", a, err)
	}
	b, _, err := readPilotRegistration(ctx, store, "r", "b")
	if err != nil || b == nil || b.ExpiresAt.UnixNano() != expiry {
		t.Fatalf("second registration changed %v %v", b, err)
	}
}
