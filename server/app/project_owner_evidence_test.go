package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/mindfs"
)

// Keep the real workspace, grant resolver, dispatcher and bound tool handlers.
// Only the model and its adapter capability probe are test doubles.
type evidenceAgent struct {
	ready chan evidenceTurn
	done  chan struct{}
}

type evidenceTurn struct {
	ctx   context.Context
	tools map[string]mindfs.RouterToolSpec
}

func (*evidenceAgent) CloseRouterSession(context.Context, string, string) error { return nil }
func (a *evidenceAgent) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	turn := evidenceTurn{ctx, map[string]mindfs.RouterToolSpec{}}
	for _, tool := range req.Tools {
		turn.tools[tool.Name] = tool
	}
	select {
	case a.ready <- turn:
		select {
		case <-a.done:
		case <-ctx.Done():
		}
	case <-ctx.Done():
	}
	return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
}

func (turn evidenceTurn) call(name string, args map[string]any) (string, error) {
	h := turn.tools[name].Handler
	if h == nil {
		return "", fmt.Errorf("missing %s", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	return h(turn.ctx, raw)
}

type evidenceCard struct {
	task, run, head, marker string
}

func (turn evidenceTurn) page(c evidenceCard, offset int) (string, error) {
	return turn.call("project_inspect", map[string]any{"view": "owner_evidence", "task": c.task, "run_id": c.run, "offset": offset})
}

func (turn evidenceTurn) readAll(t *testing.T, c, other evidenceCard) string {
	t.Helper()
	var body strings.Builder
	offset := 0
	for n := 1; n <= 10; n++ {
		raw, err := turn.page(c, offset)
		if err != nil {
			t.Errorf("%s owner_evidence offset=%d: %v", c.task, body.Len(), err)
			return ""
		}
		var page struct {
			Task                      string `json:"task_id"`
			Run                       string `json:"run_id"`
			Next                      *int   `json:"next_offset"`
			Offset, Revision          int
			Commit, Content, Snapshot string
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || page.Offset != body.Len() || page.Content == "" || page.Task != c.task || page.Run != c.run || page.Revision != 1 || page.Commit != c.head {
			t.Fatalf("incorrect page %d for %s: %v", n, c.task, err)
		}
		body.WriteString(page.Content)
		if page.Next == nil {
			if n < 3 || len(page.Snapshot) != 64 || strings.Count(body.String(), "+// "+c.marker+" 核对\n") != 1600 || strings.Contains(body.String(), other.marker) || !strings.Contains(body.String(), "diff --git a/main.go b/main.go") {
				t.Fatalf("incorrect evidence for %s after %d pages", c.task, n)
			}
			t.Logf("%s pages=%d bytes=%d snapshot=%s", c.task, n, body.Len(), page.Snapshot)
			return page.Snapshot
		}
		if *page.Next != body.Len() || page.Snapshot != "" {
			t.Fatal("invalid cursor or premature snapshot")
		}
		offset = *page.Next
		if n == 1 {
			if out, err := turn.page(other, *page.Next); out != "" || !errors.Is(err, mindfs.ErrProjectActionSubmitConflict) {
				t.Fatalf("mixed pages: %v", err)
			}
			if out, err := turn.page(c, *page.Next+1); out != "" || !errors.Is(err, mindfs.ErrProjectActionSubmitConflict) {
				t.Fatalf("skipped byte: %v", err)
			}
		}
	}
	t.Fatal("evidence did not terminate")
	return ""
}

func TestProjectOwnerEvidenceWorkspace(t *testing.T) {
	runOwnerEvidenceWorkspace(t, false)
}

func TestProjectOwnerEvidenceMigrated(t *testing.T) {
	runOwnerEvidenceWorkspace(t, true)
}

func runOwnerEvidenceWorkspace(t *testing.T, migrated bool) {
	dbDir := t.TempDir()
	t.Setenv(mindfs.TestTaskDBDirEnv, dbDir)
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
	svc := ws.Kanban
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	git := func(path string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", path}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(dir, "init", "-b", "main")
	git(dir, "config", "user.name", "fixture")
	git(dir, "config", "user.email", "fixture@example.invalid")
	must(os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/*\n!/.gitignore\n!/main.go\n"), 0600))
	must(os.WriteFile(filepath.Join(dir, "main.go"), []byte("package base\n"), 0600))
	git(dir, "add", ".gitignore", "main.go")
	git(dir, "commit", "-m", "base")
	root, err := ws.Dirs.Upsert(dir)
	must(err)
	v, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	must(err)
	if !v.Active {
		t.Fatal("project owner requires activation")
	}
	main := v.Main
	src := newProjectDialogReadGrantSource(mgr, svc).(*projectDialogReadGrantSource)
	access, err := src.resolveProjectAccess(ctx, mindfs.ProjectDialogReadGrantRequest{
		ProjectID: main.ProjectID, ContextKey: main.ContextKey, OwnerID: main.OwnerID, Ref: main.Ref, RootID: root.ID, RootPath: dir, Adapter: "claude",
	})
	must(err)
	actor := access.ActorID
	if !access.WorkspaceOwner || access.MandateGeneration != 0 || actor != main.OwnerID || actor == svc.ApprovalUser() || !src.ProjectOwnerAccess(ctx, main, svc.ApprovalUser()) {
		t.Fatal("expected verified workspace owner with distinct project and account identities")
	}
	t.Logf("read actor=%s, pilot actor=workspace account, distinct=true, owner verified=true", actor)
	var cards []evidenceCard
	for _, name := range []string{"amber", "violet"} {
		id := "task-" + name
		path := filepath.Join(dir, ".worktree", id)
		git(dir, "worktree", "add", "-b", id, path, "main")
		marker := "only-" + name
		content := "package example\n" + strings.Repeat("// "+marker+" 核对\n", 1600)
		must(os.WriteFile(filepath.Join(path, "main.go"), []byte(content), 0600))
		git(path, "commit", "-am", id)
		task := mindfs.Task{ID: id, RootID: root.ID, Status: mindfs.StatusPending, CreateWorktree: true, WorktreePath: path, WorktreeBranch: id, WorktreeBuilt: true}
		if name == "amber" {
			// Auto-created tasks persist the request (no branch override).
			task.WorktreeBranchMode, task.WorktreeBranch, task.WorktreeRootID = "new", "", root.ID
		}
		_, err := v.Store.CreateTask(ctx, task, mindfs.TaskEvent{ID: "evt-" + id, TaskID: id, Type: "task_created", Payload: `{"input":"check delivery"}`, CreatedAt: time.Now()})
		must(err)
		if name == "amber" {
			_, err = v.Store.UpsertWorktreeEntry(ctx, mindfs.WorktreeEntry{TaskID: id, WorktreeID: "primary", Branch: id, Path: path, RootID: root.ID})
			must(err)
		}
		_, err = svc.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: root.ID, Ref: main.Ref, OwnerID: main.OwnerID, TaskID: id, ContextKey: mindfs.ProjectTaskContextKey(id)})
		must(err)
		run := &mindfs.Runflow{ID: "run-" + name, TaskID: id, Revision: 1, IntegrationBranch: id,
			Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "build", Kind: mindfs.NodeKindAgent, Params: map[string]any{"prompt": "build"}}}}}
		must(v.Store.CreateRunflowAndSetEngine(ctx, run))
		cards = append(cards, evidenceCard{id, run.ID, git(path, "rev-parse", "HEAD"), marker})
	}
	if migrated {
		git(dir, "switch", "-c", "integration")
		git(dir, "merge", "--no-ff", "--no-edit", cards[0].task)
		git(dir, "switch", "main")
		git(dir, "merge", "--no-ff", "--no-edit", "integration")
	}
	// Recreate the previous route input only in this fixture's private database.
	key := sha256.Sum256([]byte(dir))
	db, err := sql.Open("sqlite", filepath.Join(dbDir, fmt.Sprintf("mindfs-tasks-%x", key[:8]), "mindfs-tasks.db")+"?mode=rw")
	must(err)
	defer db.Close()
	if migrated {
		_, err = db.ExecContext(ctx, `CREATE TABLE project_task_cutover AS SELECT root_id,task_id,project_id,context_key,owner_id,node_id,root_instance,binding_revision,binding_task_id,session_key,owner_side,phase,7 AS generation,created_at,updated_at FROM project_task_routes;
 CREATE TABLE project_pilot_registration AS SELECT root_id,task_id,project_id,root_instance,binding_revision,generation,'previous-account' AS actor_id,? AS expires_ns,0 AS owner_revision,0 AS revoked FROM project_task_cutover;
 DROP VIEW project_task_routes`, time.Now().Add(time.Hour).UnixNano())
		must(err)
		for _, card := range cards {
			route, err := svc.ProjectTaskRoute(ctx, root.ID, card.task)
			must(err)
			if route.Generation != 7 || !route.Eligible {
				t.Fatal("missing active migrated route")
			}
		}
	}
	agent := &evidenceAgent{make(chan evidenceTurn), make(chan struct{})}
	svc.SetRouterAgent(agent)
	msg := lcPostDialog(t, svc, root.ID, main.Ref, main.ContextKey, "read-only", "inspect deliveries")
	var turn evidenceTurn
	select {
	case turn = <-agent.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("missing dialog turn")
	}
	defer func() {
		close(agent.done)
		lcWaitFor(t, "dialog processed", func() bool { return lcReceiptState(t, svc, root.ID, msg.ID) == mindfs.ProjectInboxProcessed })
	}()
	for _, c := range append([]evidenceCard{{head: git(dir, "rev-parse", "HEAD")}}, cards...) {
		args := map[string]any{}
		if c.task != "" {
			args["task_id"] = c.task
		}
		if c.task == "task-amber" {
			out, err := turn.call("router_git_inspect", map[string]any{"task_id": c.task, "worktree_id": "primary"})
			if err != nil || !strings.Contains(out, c.head) {
				t.Fatalf("explicit primary inspection failed: %v", err)
			}
		}
		raw, err := turn.call("router_git_inspect", args)
		must(err)
		var status struct {
			Head, Branch string
			Total        int
		}
		must(json.Unmarshal([]byte(raw), &status))
		if status.Head != c.head || status.Total != 0 {
			t.Fatalf("unexpected tree: %s", raw)
		}
		t.Logf("router_git_inspect branch=%s clean=true head_matches=true", status.Branch)
		args["path"] = "main.go"
		raw, err = turn.call("router_read_file", args)
		must(err)
		if c.task == "" {
			if !strings.Contains(raw, "package base") && !(migrated && strings.Contains(raw, "only-amber")) {
				t.Fatal("missing main content")
			}
			continue
		}
		if !strings.Contains(raw, c.marker) {
			t.Fatal("missing task content")
		}

	}
	a, b := cards[0], cards[1]
	shell := func(argv []string, taskID string) (string, error) {
		args := map[string]any{"argv": argv}
		if taskID != "" {
			args["task_id"] = taskID
		}
		return turn.call("router_readonly_shell", args)
	}
	if got, err := shell([]string{"git", "status"}, a.task); err != nil || !strings.Contains(got, a.head) {
		t.Fatalf("shell missed task tree: %v", err)
	}
	if got, err := shell([]string{"cat", "main.go"}, b.task); err != nil || !strings.Contains(got, b.marker) || strings.Contains(got, a.marker) {
		t.Fatalf("shell selected wrong checkout: %v", err)
	}
	if got, err := shell([]string{"cat", ".worktree/" + b.task + "/main.go"}, ""); err == nil || got != "" {
		t.Fatal("shell read nested checkout without binding")
	}
	if got, err := shell([]string{"git", "status"}, "task-foreign"); err == nil || got != "" {
		t.Fatal("shell accepted unknown task")
	}
	wrong := a
	wrong.run = b.run
	if out, err := turn.page(wrong, 0); out != "" || !errors.Is(err, mindfs.ErrProjectCutoverTargetMismatch) {
		t.Fatalf("wrong run: %v", err)
	}
	first, second := turn.readAll(t, a, b), turn.readAll(t, b, a)
	if first == "" || second == "" {
		return
	}
	if first == second || turn.readAll(t, a, b) != first || turn.readAll(t, b, a) != second {
		t.Fatal("snapshots not distinct and reproducible")
	}

	// Each change starts from a fresh, readable first page. Restore the
	// fixture and verify the same delivery remains readable between cases.
	account := svc.ApprovalUser()
	for _, tc := range []struct {
		name, query string
		original    string
	}{
		{"account", "", account},
		{"owner", "UPDATE project_owners SET owner_id=? WHERE project_id=?", main.OwnerID},
		{"unbound", "UPDATE project_contexts SET context_key=? WHERE task_id=?", mindfs.ProjectTaskContextKey(a.task)},
		{"project", "UPDATE project_contexts SET project_id=? WHERE task_id=?", main.ProjectID},
		{"root", "UPDATE project_contexts SET root_instance=? WHERE task_id=?", main.Ref.RootInstance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := turn.page(a, 0)
			var page struct {
				Next    int `json:"next_offset"`
				Content string
			}
			if err != nil || json.Unmarshal([]byte(raw), &page) != nil || page.Next <= 0 || page.Content == "" {
				t.Fatal("missing first page")
			}
			change := func(value string) {
				if tc.query == "" {
					svc.SetApprovalUserProvider(func() string { return value })
					return
				}
				id := a.task
				if tc.name == "owner" {
					id = main.ProjectID
				}
				result, err := db.ExecContext(ctx, tc.query, value, id)
				if err != nil {
					t.Fatal(err)
				}
				if n, err := result.RowsAffected(); err != nil || n != 1 {
					t.Fatal("fixture binding unchanged")
				}
			}
			change("different")
			defer change(tc.original)
			out, err := turn.page(a, page.Next)
			if tc.name == "owner" || tc.name == "account" {
				if err == nil || out != "" {
					t.Errorf("expected identity rejection, bytes=%d err=%v", len(out), err)
				}
				return
			}
			// project_inspect hides tasks outside the main scope with a metadata-only response.
			var reply map[string]any
			if err != nil || json.Unmarshal([]byte(out), &reply) != nil || len(reply) != 5 || reply["state"] != "not_found" || reply["view"] != "owner_evidence" || reply["project_id"] != main.ProjectID || reply["root_id"] != root.ID || reply["as_of"] == nil {
				t.Errorf("expected not_found metadata only, bytes=%d err=%v", len(out), err)
			}
		})
		if turn.readAll(t, a, b) != first {
			t.Fatal("restored snapshot changed")
		}
	}
	raw, err := turn.page(a, 0)
	must(err)
	var cursor struct {
		Next int `json:"next_offset"`
	}
	must(json.Unmarshal([]byte(raw), &cursor))
	if cursor.Next <= 0 {
		t.Fatal("missing cursor")
	}
	run, err := v.Store.RunflowByID(ctx, a.run)
	must(err)
	run.Graph.Nodes[0].Params["prompt"] = "revised"
	must(v.Store.EditRunflowGraph(ctx, a.run, 1, run.Graph))
	if out, err := turn.page(a, cursor.Next); out != "" || !errors.Is(err, mindfs.ErrProjectActionSubmitConflict) {
		t.Fatalf("revision changed: %v", err)
	}
	if !migrated {
		// A task tip on the mainline has no independently provable delivery
		// range. The owner can inspect this fact but cannot submit a snapshot.
		git(dir, "merge", "--ff-only", b.task)
		out, err := turn.page(b, 0)
		must(err)
		var info struct{ State, Commit, Snapshot string }
		must(json.Unmarshal([]byte(out), &info))
		if info.State != "no_distinct_delivery" || info.Commit != b.head || info.Snapshot != "" {
			t.Fatalf("unexpected unprovable delivery: %+v", info)
		}
	}
	task, err := v.Store.GetTask(ctx, b.task)
	must(err)
	task.WorktreeBranch = a.task
	must(v.Store.SetWorktreeRefsAndTask(ctx, task))
	if out, err := turn.page(b, 0); out != "" || err == nil || !strings.Contains(err.Error(), "WORKTREE_NOT_BOUND") {
		t.Fatalf("branch mismatch: %v", err)
	}
	svc.SetApprovalUserProvider(func() string { return "different-account" })
	if got, err := shell([]string{"cat", "main.go"}, a.task); err == nil || got != "" {
		t.Fatal("shell survived changed account")
	}
	if out, err := turn.page(a, 0); out != "" || err == nil {
		t.Fatalf("changed account read evidence: %v", err)
	}
}
