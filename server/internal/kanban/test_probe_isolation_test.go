package kanban

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

func TestKanbanTestProbeNeverWritesProductionDeviceDB(t *testing.T) {
	if kanbanTestConfigHome == "" {
		t.Fatal("TestMain must redirect XDG_CONFIG_HOME for the whole package")
	}
	t.Setenv(TestTaskDBDirEnv, "")
	if got := os.Getenv("XDG_CONFIG_HOME"); got != kanbanTestConfigHome {
		t.Fatalf("XDG_CONFIG_HOME = %q, want package temp %q", got, kanbanTestConfigHome)
	}
	root := t.TempDir()
	resolved, err := taskDBPath(fs.NewRootInfo("root-probe", "probe", root))
	if err != nil {
		t.Fatalf("taskDBPath: %v", err)
	}
	if !strings.HasPrefix(filepath.Clean(resolved), filepath.Clean(kanbanTestConfigHome)+string(filepath.Separator)) {
		t.Fatalf("device DB %q escaped package temp config home %q", resolved, kanbanTestConfigHome)
	}
	store, err := NewTaskStore(fs.NewRootInfo("root-probe", "probe", root))
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	if _, err := store.CreateTask(context.Background(), Task{ID: "probe", RootID: "root-probe", Name: "probe", Status: StatusPending}, TaskEvent{}); err != nil {
		_ = store.Close()
		t.Fatalf("CreateTask: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
