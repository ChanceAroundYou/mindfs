package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
)

// Keep the real workspace, grant resolver, dispatcher and bound tool handlers.
// Only the model and its adapter capability probe are test doubles.
type evidenceAgent struct {
	ready chan evidenceTurn
	done  chan struct{}
}

type evidenceTurn struct {
	ctx   context.Context
	tools map[string]kanban.RouterToolSpec
}

func (*evidenceAgent) CloseRouterSession(context.Context, string, string) error { return nil }
func (a *evidenceAgent) RunRouterTurn(ctx context.Context, req kanban.RouterAgentRequest) (kanban.RouterAgentResult, error) {
	turn := evidenceTurn{ctx, map[string]kanban.RouterToolSpec{}}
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
	return kanban.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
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
			if out, err := turn.page(other, *page.Next); out != "" || !errors.Is(err, kanban.ErrProjectActionSubmitConflict) {
				t.Fatalf("mixed pages: %v", err)
			}
			if out, err := turn.page(c, *page.Next+1); out != "" || !errors.Is(err, kanban.ErrProjectActionSubmitConflict) {
				t.Fatalf("skipped byte: %v", err)
			}
		}
	}
	t.Fatal("evidence did not terminate")
	return ""
}

func TestProjectOwnerEvidenceWorkspace(t *testing.T) {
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
	must(v.Access.Initialize(ctx))
	v, err = ws.ProjectPilotControl.Workspace(ctx, root.ID)
	must(err)
	main := v.Main
	src := newProjectDialogReadGrantSource(mgr, svc).(*projectDialogReadGrantSource)
	_, actor, _, err := src.resolveMandate(ctx, kanban.ProjectDialogReadGrantRequest{
		ProjectID: main.ProjectID, ContextKey: main.ContextKey, OwnerID: main.OwnerID, Ref: main.Ref, RootID: root.ID, RootPath: dir, Adapter: "claude",
	})
	must(err)
	if actor != main.OwnerID || actor == svc.ApprovalUser() || !src.ProjectOwnerAccess(ctx, main, svc.ApprovalUser()) {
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
		task := kanban.Task{ID: id, RootID: root.ID, Status: kanban.StatusPending, CreateWorktree: true, WorktreePath: path, WorktreeBranch: id, WorktreeBuilt: true}
		_, err := v.Store.CreateTask(ctx, task, kanban.TaskEvent{ID: "evt-" + id, TaskID: id, Type: "task_created", Payload: `{"input":"check delivery"}`, CreatedAt: time.Now()})
		must(err)
		_, err = svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: root.ID, Ref: main.Ref, OwnerID: main.OwnerID, TaskID: id, ContextKey: kanban.ProjectTaskContextKey(id)})
		must(err)
		_, err = svc.ProjectPilotFreezeTask(ctx, root.ID, id, 0)
		must(err)
		_, err = svc.ProjectPilotSwitchToProjectTask(ctx, root.ID, id, 1)
		must(err)
		_, err = svc.BindProjectTask(ctx, root.ID, id, 2, svc.ApprovalUser())
		must(err)
		run := &kanban.Runflow{ID: "run-" + name, TaskID: id, Revision: 1, IntegrationBranch: id,
			Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "build", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "build"}}}}}
		must(v.Store.CreateRunflowAndSetEngine(ctx, run))
		cards = append(cards, evidenceCard{id, run.ID, git(path, "rev-parse", "HEAD"), marker})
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
		lcWaitFor(t, "dialog processed", func() bool { return lcReceiptState(t, svc, root.ID, msg.ID) == kanban.ProjectInboxProcessed })
	}()
	for _, c := range append([]evidenceCard{{head: git(dir, "rev-parse", "HEAD")}}, cards...) {
		args := map[string]any{}
		if c.task != "" {
			args["task_id"] = c.task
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
			if !strings.Contains(raw, "package base") {
				t.Fatal("missing main content")
			}
			continue
		}
		if !strings.Contains(raw, c.marker) {
			t.Fatal("missing task content")
		}
		raw, err = turn.call("project_inspect", map[string]any{"view": "preflight", "task": c.task})
		must(err)
		var pre struct {
			Eligible   bool
			Explicit   bool `json:"explicit_pilot"`
			Phase      string
			Generation int
		}
		must(json.Unmarshal([]byte(raw), &pre))
		if !pre.Eligible || !pre.Explicit || pre.Phase != "active" || pre.Generation != 2 {
			t.Fatal(raw)
		}
		t.Logf("%s active eligible explicit_pilot generation=2", c.task)
	}
	a, b := cards[0], cards[1]
	wrong := a
	wrong.run = b.run
	if out, err := turn.page(wrong, 0); out != "" || !errors.Is(err, kanban.ErrProjectCutoverTargetMismatch) {
		t.Fatalf("wrong run: %v", err)
	}
	first, second := turn.readAll(t, a, b), turn.readAll(t, b, a)
	if first == "" || second == "" {
		return
	}
	if first == second || turn.readAll(t, a, b) != first || turn.readAll(t, b, a) != second {
		t.Fatal("snapshots not distinct and reproducible")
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
	if out, err := turn.page(a, cursor.Next); out != "" || !errors.Is(err, kanban.ErrProjectActionSubmitConflict) {
		t.Fatalf("revision changed: %v", err)
	}
	_, err = svc.ProjectPilotRevoke(ctx, root.ID, a.task, 2)
	must(err)
	if out, err := turn.page(a, 0); out != "" || !errors.Is(err, kanban.ErrProjectDialogActionNotPiloted) {
		t.Fatalf("revoked binding: %v", err)
	}
	task, err := v.Store.GetTask(ctx, b.task)
	must(err)
	task.WorktreeBranch = a.task
	must(v.Store.SetWorktreeRefsAndTask(ctx, task))
	if out, err := turn.page(b, 0); out != "" || err == nil || !strings.Contains(err.Error(), "WORKTREE_NOT_BOUND") {
		t.Fatalf("branch mismatch: %v", err)
	}
}
