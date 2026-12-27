package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// The child exits in the model callback after the workflow is committed but
// before the model can return a result or the service can record turn usage.
func TestProjectDialogProcessExit(t *testing.T) {
	const env = "MINDFS_TEST_DIALOG_CRASH_FIXTURE"
	type fixture struct {
		Root         string
		Binding      ProjectContext
		Message, Run string
	}
	if dir := os.Getenv(env); dir != "" {
		var fx *lcDialogActionFixture
		var state fixture
		fx = newLCDialogActionFixture(t, "crash_recovery", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				return RouterAgentResult{}, err
			}
			started, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "crash-graph"))
			if err != nil {
				return RouterAgentResult{}, err
			}
			state.Run = started.RunID
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			os.Exit(42)
			return RouterAgentResult{}, nil
		})
		fx.switchTaskToProject(t, "task-a")
		fx.registerPilot(t, "task-a", 2)
		msg := fx.postMessage(t, "original", "启动工作")
		fx.mustAuthorizeDialogAction(t, msg.ID, 0)
		state = fixture{Root: fx.store.root.RootPath, Binding: fx.mainBinding(t), Message: msg.ID}
		_, err := fx.svc.RunProjectDialogTurn(t.Context(), msg, 0)
		t.Fatalf("did not reach launch: %v", err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProjectDialogProcessExit$")
	child.Env = append(os.Environ(), env+"="+dir, "TMPDIR="+dir, "TMP="+dir, "TEMP="+dir)
	output, err := child.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 42 {
		t.Fatalf("child exit: %v %s", err, output)
	}
	var state fixture
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &state); err != nil || state.Run == "" {
		t.Fatalf("bad fixture %v", err)
	}
	c := state.Binding
	svc := NewService(testRoots{root: fs.NewRootInfo(c.RootID, c.RootID, state.Root)})
	store, err := svc.taskStore(c.RootID)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for range 2 {
		if err = svc.recoverDialogReplies(ctx, store, c); err != nil {
			t.Fatal(err)
		}
		result, err := svc.ProjectDialogResult(ctx, c, state.Message)
		if err != nil || result.State != ProjectInboxProcessed || !strings.Contains(result.Body, state.Run) {
			t.Fatalf("lost recovery: %+v err=%v", result, err)
		}
	}
	runs, err := store.ListRunflowsForTask(ctx, "task-task-a")
	if err != nil || len(runs) != 1 || runs[0].ID != state.Run {
		t.Fatalf("wrong runs count=%d err=%v", len(runs), err)
	}
}
