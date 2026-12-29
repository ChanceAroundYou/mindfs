package kanban

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectPrimaryAutoBranch(t *testing.T) {
	f := newCompletionFixture(t, nil)
	task := f.task
	task.WorktreePath = filepath.Join(f.store.root.RootPath, ".worktree", "task-317")
	task.WorktreeRootID = task.RootID
	task.WorktreeBuilt = true
	task.CreateWorktree = true
	task.WorktreeBranchMode = "new"
	task.WorktreeBranch = ""
	active := WorktreeEntry{TaskID: task.ID, RootID: task.RootID, Path: task.WorktreePath, Branch: "task-317", WorktreeID: "actual", State: WorktreeStateActive}
	for _, tc := range []struct {
		name      string
		configure func(*Task, *WorktreeEntry)
		want      string
	}{
		{"active", nil, "task-317"},
		{"closed", func(_ *Task, e *WorktreeEntry) { e.State = WorktreeStateClosed }, ""},
		{"node only", func(_ *Task, e *WorktreeEntry) { e.RunflowNodeID = "other" }, ""},
		{"foreign root", func(_ *Task, e *WorktreeEntry) { e.RootID = "other" }, ""},
		{"explicit mismatch", func(a *Task, _ *WorktreeEntry) { a.WorktreeBranch = "other" }, ""},
		{"dirty binding", func(a *Task, _ *WorktreeEntry) { a.WorktreeRootID = "other" }, ""},
		{"missing branch", func(_ *Task, e *WorktreeEntry) { e.Branch = "" }, ""},
		{"ambiguous", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, e := task, active
			if tc.configure != nil {
				tc.configure(&a, &e)
			}
			rows := []WorktreeEntry{e}
			if tc.name == "ambiguous" {
				e.WorktreeID = "second"
				e.Branch = "different"
				rows = append(rows, e)
			}
			for _, id := range []string{"", "actual"} {
				if branch := projectPrimaryReadBranch(a, rows, id); branch != tc.want {
					t.Errorf("id=%q got %q want %q", id, branch, tc.want)
				}
			}
		})
	}
	if b := projectPrimaryReadBranch(task, nil, ""); b != "task-317" {
		t.Fatalf("legacy built tree: %q", b)
	}
	if b := projectPrimaryReadBranch(task, nil, "missing"); b != "" {
		t.Fatal("accepted missing explicit entry")
	}
	if b := projectPrimaryReadBranch(task, []WorktreeEntry{active}, "missing"); b != "" {
		t.Fatal("accepted wrong id")
	}
	wrongPrimary := active
	wrongPrimary.Path = filepath.Join(task.WorktreePath, "elsewhere")
	if b := projectPrimaryReadBranch(task, []WorktreeEntry{wrongPrimary}, ""); b != "" {
		t.Fatal("bypassed a stale registration using the legacy auto-branch fallback")
	}
	task.WorktreeBranchMode = "existing"
	if b := projectPrimaryReadBranch(task, nil, ""); b != "" {
		t.Fatal("guessed an existing branch")
	}
}

// Opt-in read-only replay. Only task metadata is simulated. The checkouts,
// registration in Git and delivered objects are those of the retained trees.
func TestProjectRetainedAutoTrees(t *testing.T) {
	dir := os.Getenv("MINDFS_TEST_PROJECT_REPO")
	trees := strings.Fields(os.Getenv("MINDFS_TEST_PROJECT_TREES"))
	if dir == "" || len(trees) == 0 {
		t.Skip("requires retained task trees")
	}
	for _, name := range trees {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newCompletionFixture(t, nil)
			task := f.task
			task.RootID = f.store.root.ID
			task.WorktreePath = filepath.Join(dir, ".worktree", name)
			task.WorktreeRootID = task.RootID
			task.WorktreeBuilt = true
			task.CreateWorktree = true
			task.WorktreeBranchMode = "new"
			task.WorktreeBranch = ""
			if err := f.store.SetWorktreeRefsAndTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			new(Service).registerPrimaryWorktree(ctx, f.store, task)
			main := &routerReadTarget{root: dir, auth: RouterReadAuthorization{RootID: task.RootID, RootPath: dir}}
			target, err := projectWorktreeTarget(ctx, f.store, main, task.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			explicit, err := projectWorktreeTarget(ctx, f.store, main, task.ID, name)
			if err != nil || explicit.root != target.root || target.root != task.WorktreePath {
				t.Fatalf("selectors disagree: %v", err)
			}
			var ev ownerEvidence
			ev.baseline, err = CaptureProjectDeliveryBaseline(ctx, target.root)
			if err != nil || !ev.baseline.Git || ev.baseline.Dirty {
				t.Fatalf("baseline: %v", err)
			}
			ev.fork, err = projectDeliveryForkForRead(ctx, target.root, name, ev.baseline.Commit, true)
			if name == os.Getenv("MINDFS_TEST_NO_DELIVERY") {
				if !errors.Is(err, errNoDistinctDelivery) {
					t.Fatalf("expected an unprovable range, got %q, %v", ev.fork, err)
				}
				t.Log("no_distinct_delivery")
				return
			}
			if err != nil || ev.fork == "" {
				t.Fatalf("range: %v", err)
			}
			patch, err := ev.readPatch(ctx, target)
			if err != nil || patch == "" {
				t.Fatalf("patch: %v", err)
			}
			t.Logf("files=%d bytes=%d", len(ev.files), len(patch))
		})
	}
}
