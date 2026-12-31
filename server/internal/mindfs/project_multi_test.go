package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestProjectMultiRegistration(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	first := lcCutoverTaskID
	const second = "task_secondary"
	f.createTask(second)
	f.bindTask(second, 1)
	for _, id := range []string{first, second} {
		gen := lcControlToProject(t, f, id)
		if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, id, gen, "operator", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	fresh := NewService(testRoots{root: f.e.root})
	fresh.stores = map[string]*TaskStore{f.root: f.e.store}
	for _, id := range []string{first, second} {
		p, err := fresh.ProjectPilotPreflight(f.ctx, f.root, id)
		if err != nil || !p.Pilot.Eligible || p.Pilot.TaskID != id {
			t.Fatalf("fresh: %+v %v", p, err)
		}
	}
	for range 2 {
		if err := fresh.recoverProjectTaskWake(f.ctx, f.e.store, "account", f.now); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := f.e.store.taskWakeRows(f.ctx, "account")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := f.e.store.taskWakeRowsFor(f.ctx, f.e.store.db, "account", second)
	if err != nil || len(selected) != 2 || selected[0].TaskID != second || selected[1].TaskID != second || (selected[0].project == nil) == (selected[1].project == nil) {
		t.Fatalf("single task subscriptions: %v %v", selected, err)
	}
	counts := map[string]int{}
	for _, r := range rows {
		if r.project != nil {
			counts[r.TaskID]++
		}
	}
	if counts[first] != 1 || counts[second] != 1 {
		t.Fatalf("subscriptions %+v", counts)
	}
	if _, err := fresh.ProjectPilotRevoke(f.ctx, f.root, first, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, second, 2, "operator", time.Hour); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatal(err)
	}
	a, _ := f.svc.ProjectPilotPreflight(f.ctx, f.root, first)
	b, _ := f.svc.ProjectPilotPreflight(f.ctx, f.root, second)
	if a.Pilot.Eligible || !b.Pilot.Eligible {
		t.Fatalf("revocation leaked: %+v %+v", a, b)
	}
}

func TestProjectMultiDialogTargets(t *testing.T) {
	var f *lcDialogActionFixture
	var target string
	ctx := context.Background()
	f = newLCDialogActionFixture(t, "project_multi", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		turn, ok := ProjectContextTurnFromContext(ctx)
		if !ok || !turn.HasPilotApprovalChannel(context.Background()) {
			t.Fatal("missing approval channel")
		}
		first := turn.dialogPilot
		var capabilities RouterToolSpec
		for _, candidate := range req.Tools {
			if candidate.Name == "router_capabilities" && candidate.Handler != nil {
				capabilities = candidate
				break
			}
		}
		if capabilities.Handler == nil {
			t.Fatal("router_capabilities was not bound")
		}
		target = f.tasks["task-b"]
		if first.TaskID == target {
			target = f.tasks["task-a"]
		}
		firstAvailable := true
		call := func(task string, want bool) {
			t.Helper()
			raw, _ := json.Marshal(map[string]string{"name": projectActionToolName, "task": task})
			got, err := capabilities.Handler(ctx, raw)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				PilotTask string `json:"task_id"`
				Targets   []struct {
					TaskID    string `json:"task_id"`
					Available bool   `json:"available"`
				} `json:"targets"`
				Tools []projectCapability `json:"tools"`
			}
			if err := json.Unmarshal([]byte(got), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Tools) != 1 || result.Tools[0].Name != projectActionToolName || result.Tools[0].Available != want {
				t.Fatalf("task %q capability: %s", task, got)
			}
			available := map[string]bool{}
			for _, item := range result.Targets {
				available[item.TaskID] = item.Available
			}
			if task == "" && (len(result.Targets) != 2 || available[first.TaskID] != firstAvailable || !available[target]) {
				t.Fatalf("wrong available targets: %s", got)
			}
			if task != "" && (len(result.Targets) != 1 || result.Targets[0].TaskID != task || available[task] != want) {
				t.Fatalf("unexpected single-card targets: %+v", result.Targets)
			}
			if result.PilotTask != task {
				t.Fatalf("wrong current target: %s", got)
			}
		}
		call(first.TaskID, true)
		call(target, true)
		call("", true)
		if _, err := capabilities.Handler(ctx, []byte(`{"task":"other-project-task"}`)); err == nil {
			t.Fatal("unknown task must not be exposed")
		}
		if _, err := f.svc.ProjectPilotRevoke(ctx, f.rootID, first.TaskID, 2); err != nil {
			return RouterAgentResult{}, err
		}
		if turn.hasApprovalFor(context.Background(), first) || !turn.HasPilotApprovalChannel(context.Background()) {
			t.Fatal("revoking the first target must not affect other approvals")
		}
		firstAvailable = false
		call(first.TaskID, false)
		call(target, true)
		call("", true)
		label := "task-a"
		if f.tasks[label] != first.TaskID {
			label = "task-b"
		}
		co := f.store.ProjectCutover()
		if _, err := co.Freeze(ctx, ProjectCutoverRequest{RootID: f.rootID, TaskID: first.TaskID, Binding: f.binds[label], ExpectedGeneration: 2}); err != nil {
			t.Fatal(err)
		}
		if _, err := co.RollbackToLegacy(ctx, ProjectCutoverRequest{RootID: f.rootID, TaskID: first.TaskID, Binding: f.binds[label], ExpectedGeneration: 3}); err != nil {
			t.Fatal(err)
		}
		call(first.TaskID, false)
		call(target, true)
		call("", true)
		reply, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, target, "second"))
		if err != nil {
			return RouterAgentResult{}, err
		}
		if reply.State != "approval_requested" || reply.Started {
			return RouterAgentResult{}, errors.New("missing approval gate")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "operator", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	user := func() string { return "operator" }
	life := NewPendingAskApprovalLifecycle(f.svc, user)
	f.svc.SetApprovalCreator(life)
	f.svc.SetApprovalUserProvider(user)
	for _, label := range []string{"task-a", "task-b"} {
		f.switchTaskToProject(t, label)
		if _, err := f.svc.ProjectPilotRegister(ctx, f.rootID, f.tasks[label], 2, user(), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	msg := f.postMessage(t, "multi", "second")
	f.serveProjectDialog(t, msg)
	a := mustResumeAsk(t, f, msg.ID)
	if a.TaskID != target {
		t.Fatalf("wrong approval task %s", a.TaskID)
	}
	res, err := f.svc.ResumeApprovedProjectAction(ctx, claimResume(t, life, a))
	if err != nil || !res.Started {
		t.Fatalf("second grant failed: %+v %v", res, err)
	}
}
