package kanban

import (
	"context"
	"errors"
	"strings"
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
		if !ok || !turn.HasPilotApprovalChannel() {
			t.Fatal("missing approval channel")
		}
		first := turn.dialogPilot
		for _, candidate := range req.Tools {
			if candidate.Name != "router_capabilities" || candidate.Handler == nil {
				continue
			}
			got, err := candidate.Handler(ctx, []byte(`{}`))
			if err != nil || !strings.Contains(got, `"pilot_task":"`+first.TaskID+`"`) {
				t.Fatalf("capabilities referred to a different task: %s %v", got, err)
			}
		}
		if _, err := f.svc.ProjectPilotRevoke(ctx, f.rootID, first.TaskID, 2); err != nil {
			return RouterAgentResult{}, err
		}
		if turn.hasApprovalFor(first) || !turn.HasPilotApprovalChannel() {
			t.Fatal("revoking the first target must not affect other approvals")
		}
		target = f.tasks["task-b"]
		if first.TaskID == target {
			target = f.tasks["task-a"]
		}
		reply, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, target, "second"))
		if err != nil {
			return RouterAgentResult{}, err
		}
		if reply.State != "approval_requested" || reply.Started {
			return RouterAgentResult{}, errors.New("missing approval gate")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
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
