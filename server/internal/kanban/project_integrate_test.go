package kanban

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise actual Git worktrees in a temporary repository; no production paths.
func TestProjectIntegrationSnapshotAndReclaim(t *testing.T) {
	ctx := context.Background()
	rootDir := newGitRoot(t)
	if err := os.WriteFile(filepath.Join(rootDir, ".git", "info", "exclude"), []byte(".mindfs/\n.worktree/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	svc, root, store := newTaskWorktreeService(t, rootDir)
	detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, CreateWorktree: true})
	if err != nil {
		t.Fatal(err)
	}
	task := detail.Task
	writeCommit(t, task.WorktreePath, "delivery.txt", "delivery\n", "delivery")
	run := &Runflow{ID: "integration-test-run", TaskID: task.ID, Revision: 1, Graph: wfDef(wfNode("build", NodeKindAgent))}
	if err = store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err = store.UpsertRunflowNode(ctx, RunflowNode{ID: "integration-test-node", RunID: run.ID, NodeID: "build", Status: RunflowNodeSuccess}); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(gitForTest(t, task.WorktreePath, "rev-parse", "HEAD"))
	seq := 0
	proposal := projectCloseoutProposal{Kind: "record_acceptance", Args: projectCloseoutArgs{TaskID: task.ID, RunID: run.ID, ActionSeq: &seq}, Stamp: "review:" + head, Decision: "integration-test"}
	proposal.Ref.RootID = root.ID
	proposal.Ref.ProjectID = "test-project"
	action := proposal.actionID()
	payload, err := json.Marshal(proposal)
	if err != nil {
		t.Fatal(err)
	}
	snap := projectActionSnapshot{DecisionID: "integration-test", Payload: string(payload)}
	if err = snap.save(ctx, store, ProjectActionIntentRequestID(action)); err != nil {
		t.Fatal(err)
	}
	if err = store.AddEvent(ctx, TaskEvent{ID: "integration-test-acceptance", TaskID: task.ID, Type: "project_effect", Payload: eventPayload(map[string]any{"action_id": action, "digest": projectPayloadHash(string(payload)), "run_id": run.ID, "kind": "record_acceptance"}), CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	status, err := projectIntegrationStatus(ctx, svc, store, task, run)
	if err != nil {
		t.Fatal(err)
	}
	if status["merged"] != false {
		t.Fatalf("expected unmerged: %v", status)
	}
	stamp, err := projectIntegrationStamp(ctx, svc, store, task, run, "merge")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{task.WorktreePath, rootDir} {
		held, err := svc.AcquireNodeWriter(ctx, path, "")
		if err != nil {
			t.Fatal(err)
		}
		release, err := lockProjectIntegration(ctx, svc, store, task, run, "merge", stamp)
		held()
		if err == nil {
			release()
			t.Fatal("acquired busy tree", path)
		}
	}
	writeCommit(t, task.WorktreePath, "later.txt", "later\n", "later")
	if _, err = applyProjectIntegration(ctx, svc, store, task, run, "merge", stamp); err == nil {
		t.Fatal("changed source accepted")
	}
	gitForTest(t, task.WorktreePath, "reset", "--hard", head)
	if _, err = applyProjectIntegration(ctx, svc, store, task, run, "merge", stamp); err != nil {
		t.Fatal(err)
	}
	if _, err = projectIntegrationStamp(ctx, svc, store, task, run, "reclaim"); err == nil {
		t.Fatal("unfinished task reclaimed")
	}
	task, err = store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Status = StatusSuccess
	if err = store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	stamp, err = projectIntegrationStamp(ctx, svc, store, task, run, "reclaim")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(task.WorktreePath, "untracked"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = applyProjectIntegration(ctx, svc, store, task, run, "reclaim", stamp); err == nil {
		t.Fatal("dirty worktree reclaimed")
	}
	if err = os.Remove(filepath.Join(task.WorktreePath, "untracked")); err != nil {
		t.Fatal(err)
	}
	if _, err = applyProjectIntegration(ctx, svc, store, task, run, "reclaim", stamp); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(task.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists: %v", err)
	}
}

func applyProjectIntegration(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, operation, stamp string) (map[string]any, error) {
	release, err := lockProjectIntegration(ctx, svc, store, task, run, operation, stamp)
	if err != nil {
		return nil, err
	}
	defer release()
	return applyLockedIntegration(ctx, svc, store, task, run, operation, stamp)
}
