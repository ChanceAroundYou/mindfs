package kanban

import (
	"database/sql"
	"os"
	"testing"

	"mindfs/server/internal/fs"
)

func TestFreshTaskStoreKeepsTemplateSchemaVersion(t *testing.T) {
	tpl := os.Getenv(TestDBTemplateEnv)
	db, err := sql.Open("sqlite", tpl+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	version := func(db *sql.DB) int {
		t.Helper()
		var n int
		if err := db.QueryRow("PRAGMA schema_version").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	root := fs.NewRootInfo("new", "new", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got, want := version(store.db), version(db); got != want {
		t.Errorf("new clone repeated DDL: schema version %d, want template version %d", got, want)
	}
	var syncMode int
	if err := store.db.QueryRow("PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 1 {
		t.Errorf("disposable WAL clone synchronous=%d, want NORMAL, err=%v", syncMode, err)
	}
	var mode string
	if err := store.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode=%q, err=%v", mode, err)
	}
	if _, err := store.db.Exec("CREATE TABLE local_only (n INTEGER); DROP TABLE message_queue"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.db.QueryRow("PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 2 {
		t.Errorf("reopened DB must keep driver default, synchronous=%d err=%v", syncMode, err)
	}
	if !reopened.hasTable("local_only") || !reopened.hasTable("message_queue") {
		t.Fatal("existing database must be migrated in place")
	}
	other, err := NewTaskStore(fs.NewRootInfo("other", "other", t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if other.hasTable("local_only") {
		t.Fatal("test stores shared a database")
	}
}

func TestFixtureClosesRouterAndTaskStore(t *testing.T) {
	var router *RouterService
	var store *TaskStore
	t.Run("owner", func(t *testing.T) {
		svc, root := newTestService(t, nil)
		router = svc.RouterServiceForRoot(root.ID)
		if router == nil {
			t.Fatal("router unavailable")
		}
		store = router.taskStore()
	})
	select {
	case <-router.closed:
	default:
		t.Error("instruction scanner outlived fixture")
	}
	if err := store.db.Ping(); err == nil {
		t.Error("database pool outlived fixture")
	}
}

// Simulate a missing template file after setup. Only the verified, in-process
// image may serve fresh stores. A caller-supplied file still needs migration.
func TestFixtureReusesInProcessTemplate(t *testing.T) {
	t.Setenv(TestDBTemplateEnv, "")
	cleanup, err := setupTestDBTemplateAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	tpl := os.Getenv(TestDBTemplateEnv)
	if err := os.Rename(tpl, tpl+".bak"); err != nil {
		t.Fatal(err)
	}
	store, err := NewTaskStore(fs.NewRootInfo("cache", "cache", t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if !store.hasTable("tasks") {
		t.Fatal("missing task schema")
	}
}
