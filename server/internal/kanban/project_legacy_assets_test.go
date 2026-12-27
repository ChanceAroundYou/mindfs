package kanban

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"
)

func TestProjectLegacyAssets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, filepath.Join(dir, "db"))
	root := fs.NewRootInfo("legacy-root", "legacy-root", filepath.Join(dir, "project"))
	other := fs.NewRootInfo("other-root", "other-root", filepath.Join(dir, "other"))
	for _, r := range []fs.RootInfo{root, other} {
		if err := os.MkdirAll(filepath.Join(r.SharedMetaDir(), "upload", "2026-12-27"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	attachment := []byte("legacy attachment\nsecond line\n")
	delivery := []byte("legacy deliverable\nsecond line\n")
	write := func(path string, value []byte) {
		t.Helper()
		if err := os.WriteFile(path, value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root.SharedMetaDir(), "upload", "2026-12-27", "evidence.txt"), attachment)
	write(filepath.Join(root.RootPath, "result.txt"), delivery)
	write(filepath.Join(other.SharedMetaDir(), "upload", "2026-12-27", "evidence.txt"), []byte("other attachment"))
	write(filepath.Join(other.RootPath, "result.txt"), []byte("other deliverable"))
	dbPath, err := taskDBPath(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", taskDBDSN(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(legacyProjectTables); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO tasks (id,root_id,task_template_id,task_template_name,template_snapshot_json,status,result_summary,created_at,updated_at) VALUES ('legacy-task',?,'','','{}','done','result.txt','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO task_activities (id,task_id,type,body,created_at) VALUES ('legacy-comment','legacy-task','user_comment','[file: .mindfs/upload/2026-12-27/evidence.txt]','2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	check := func(store *TaskStore) {
		t.Helper()
		task, err := store.GetTask(ctx, "legacy-task")
		if err != nil || task.RootID != root.ID || task.ResultSummary != "result.txt" {
			t.Fatalf("task: %+v %v", task, err)
		}
		activities, err := store.ListActivities(ctx, task.ID)
		if err != nil || len(activities) != 1 {
			t.Fatalf("activities: %+v %v", activities, err)
		}
		if activities[0].Body != "[file: .mindfs/upload/2026-12-27/evidence.txt]" {
			t.Fatalf("legacy body: %q", activities[0].Body)
		}
		refs := workspaceUploads(root, activities[0].Body)
		if len(refs) != 1 || refs[0].Path != ".mindfs/upload/2026-12-27/evidence.txt" {
			t.Fatalf("invalid reference: %+v", refs)
		}
		got, err := root.ReadFile(refs[0].Path, 0, 0, "full")
		if err != nil || got.Content != string(attachment) {
			t.Fatalf("attachment: %+v %v", got, err)
		}
		got, err = root.ReadFile(task.ResultSummary, 0, 0, "full")
		if err != nil || got.Content != string(delivery) {
			t.Fatalf("delivery: %+v %v", got, err)
		}
		if rows, err := store.ListActivities(ctx, "foreign-task"); err != nil || len(rows) != 0 {
			t.Fatalf("foreign task activities: %+v %v", rows, err)
		}
		if _, err := other.ReadFile("../project/result.txt", 0, 0, "full"); err == nil {
			t.Fatal("cross-project path accepted")
		}
		got, err = other.ReadFile("result.txt", 0, 0, "full")
		if err != nil || got.Content != "other deliverable" {
			t.Fatalf("wrong project delivery: %+v %v", got, err)
		}
		got, err = other.ReadFile(".mindfs/upload/2026-12-27/evidence.txt", 0, 0, "full")
		if err != nil || got.Content != "other attachment" {
			t.Fatalf("wrong project attachment: %+v %v", got, err)
		}
	}
	open := func() *TaskStore {
		t.Helper()
		s, err := NewTaskStore(root)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	store := open()
	check(store)
	if err := store.migrate(); err != nil {
		t.Fatal(err)
	}
	check(store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = open()
	check(store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// Restore a closed pre-upgrade SQLite image; file contents stay in the project.
	write(dbPath, backup)
	store = open()
	check(store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}
