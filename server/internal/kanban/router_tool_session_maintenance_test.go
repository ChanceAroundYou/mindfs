package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mindfs/server/internal/sessionmaintenance"
)

func TestRouterSessionMaintenanceToolRecordsWriteActions(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{})
	env := &routerToolEnv{
		brief:             &SituationBrief{Task: RouterBriefTask{ID: "task-1", RootID: "root-1"}},
		collector:         collector,
		sessionMaintainer: &stubSessionMaintainer{},
	}
	tool := env.sessionMaintenanceTool()

	out, err := tool.Handler(context.Background(), json.RawMessage(`{"action":"diagnose"}`))
	if err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	if !strings.Contains(out, `"scanned":1`) || len(collector.snapshot()) != 0 {
		t.Fatalf("diagnose must be read-only, got %q and actions %#v", out, collector.snapshot())
	}

	if _, err := tool.Handler(context.Background(), json.RawMessage(`{"action":"clean_locks"}`)); err != nil {
		t.Fatalf("clean_locks: %v", err)
	}
	if _, err := tool.Handler(context.Background(), json.RawMessage(`{"action":"strip_images","session_key":"s1"}`)); err != nil {
		t.Fatalf("strip_images: %v", err)
	}
	if _, err := tool.Handler(context.Background(), json.RawMessage(`{"action":"purge_empty","session_key":"s1","confirm":true}`)); err != nil {
		t.Fatalf("purge_empty: %v", err)
	}
	actions := collector.snapshot()
	if len(actions) != 3 {
		t.Fatalf("unexpected actions: %#v", actions)
	}
	if actions[0].MaintenanceAction != "clean_locks" || actions[1].SessionKey != "s1" || !actions[2].Confirm {
		t.Fatalf("write actions did not carry maintenance fields: %#v", actions)
	}
}

func TestRouterSessionMaintenanceToolRequiresConfirmation(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{})
	env := &routerToolEnv{
		brief:             &SituationBrief{Task: RouterBriefTask{ID: "task-1", RootID: "root-1"}},
		collector:         collector,
		sessionMaintainer: &stubSessionMaintainer{},
	}
	tool := env.sessionMaintenanceTool()
	_, err := tool.Handler(context.Background(), json.RawMessage(`{"action":"purge_empty","session_key":"s1"}`))
	if err == nil || !strings.Contains(err.Error(), "confirm:true") {
		t.Fatalf("purge without confirmation must be rejected, got %v", err)
	}
	if len(collector.snapshot()) != 0 {
		t.Fatalf("rejected tool call must not record an action")
	}
}

func TestApplyRouteSessionMaintenanceRechecksConfirmation(t *testing.T) {
	stub := &stubSessionMaintainer{}
	svc := &ActivityService{sessionMaintainer: stub}
	err := svc.applyRouteSessionMaintenance(context.Background(), &RouterDecision{}, Task{RootID: "root-1"}, RouterAction{
		Kind: RouterActionSessionMaintenance, MaintenanceAction: "purge_empty", SessionKey: "s1",
	})
	if err == nil || !strings.Contains(err.Error(), "confirm:true") {
		t.Fatalf("apply must recheck confirmation, got %v", err)
	}
	if stub.purged != 0 {
		t.Fatalf("apply must not purge without confirmation")
	}
}

type recordingTaskApprovalCreator struct {
	request TaskApprovalRequest
	err     error
}

func (c *recordingTaskApprovalCreator) CreateTaskApproval(_ context.Context, in TaskApprovalRequest) (string, error) {
	c.request = in
	return "appr-1", c.err
}

func TestProtectedSessionPurgeRequestsApprovalBeforeExecution(t *testing.T) {
	stub := &stubSessionMaintainer{}
	creator := &recordingTaskApprovalCreator{}
	svc := &ActivityService{sessionMaintainer: stub, approvalCreator: creator}
	task := Task{ID: "task-1", RootID: "root-1"}
	action := RouterAction{Kind: RouterActionSessionMaintenance, MaintenanceAction: "purge_empty", SessionKey: "s1", Confirm: true, Body: "删除空会话"}
	if err := svc.applyRouteAction(context.Background(), &RouterDecision{ID: "d-1", TaskID: task.ID, RootID: task.RootID}, task, nil, &routeApplyState{}, action); err != nil {
		t.Fatalf("request purge approval: %v", err)
	}
	if stub.purged != 0 {
		t.Fatalf("purge executed before human approval: calls=%d", stub.purged)
	}
	if creator.request.ActionKind != "session.maintenance.purge_empty" || creator.request.OriginTaskID != task.ID ||
		creator.request.Payload["session_key"] != "s1" || creator.request.DecisionID != "d-1" {
		t.Fatalf("approval request = %#v", creator.request)
	}
}

func TestProtectedActionsBindRouterLocalNode(t *testing.T) {
	creator := &recordingTaskApprovalCreator{}
	svc := &ActivityService{approvalCreator: creator, routerLocalNodeID: "pc-wsl"}
	task := Task{ID: "task-1", RootID: "root-1"}
	for _, action := range []RouterAction{
		{Kind: RouterActionSessionMaintenance, MaintenanceAction: "rescue", SessionKey: "s1", Confirm: true, Body: "救援"},
		{Kind: RouterActionSessionMaintenance, MaintenanceAction: "restore", SessionKey: "s1", Confirm: true, Body: "还原"},
		{Kind: RouterActionFinishWorktree, FinishMode: "teardown", Body: "清理"},
	} {
		if err := svc.applyRouteAction(context.Background(), &RouterDecision{ID: "dec", TaskID: task.ID, RootID: task.RootID}, task, nil, &routeApplyState{}, action); err != nil {
			t.Fatalf("apply %s: %v", action.Kind, err)
		}
		if creator.request.TargetNode != "pc-wsl" || creator.request.OriginTaskID != task.ID || creator.request.TargetRootID != task.RootID {
			t.Fatalf("approval request not bound: %#v", creator.request)
		}
	}
}

func TestProtectedWorktreeTeardownRequestsApprovalBeforeExecution(t *testing.T) {
	creator := &recordingTaskApprovalCreator{}
	finisher := &stubWorktreeFinisher{}
	svc := &ActivityService{approvalCreator: creator, worktreeFinisher: finisher}
	task := Task{ID: "task-1", RootID: "root-1"}
	action := RouterAction{Kind: RouterActionFinishWorktree, FinishMode: "teardown", Body: "清理 worktree"}
	if err := svc.applyRouteAction(context.Background(), &RouterDecision{ID: "d-2", TaskID: task.ID, RootID: task.RootID}, task, nil, &routeApplyState{}, action); err != nil {
		t.Fatalf("request teardown approval: %v", err)
	}
	if finisher.teardownCalls != 0 {
		t.Fatalf("teardown executed before human approval: calls=%d", finisher.teardownCalls)
	}
	if creator.request.ActionKind != "task.worktree.teardown" || creator.request.OriginTaskID != task.ID || creator.request.Payload["task_id"] != task.ID {
		t.Fatalf("approval request = %#v", creator.request)
	}
}

type stubSessionMaintainer struct {
	purged int
}

func (s *stubSessionMaintainer) SessionMaintenanceDiagnose(context.Context, string) (sessionmaintenance.Report, error) {
	return sessionmaintenance.Report{Scanned: 1}, nil
}

func (s *stubSessionMaintainer) SessionMaintenanceCleanLocks(context.Context) (sessionmaintenance.LockResult, error) {
	return sessionmaintenance.LockResult{}, nil
}

func (s *stubSessionMaintainer) SessionMaintenanceCleanImages(context.Context, string, string) ([]sessionmaintenance.CleanResult, error) {
	return nil, nil
}

func (s *stubSessionMaintainer) SessionMaintenancePurgeEmpty(context.Context, string, string, bool) ([]sessionmaintenance.CleanResult, error) {
	s.purged++
	return nil, nil
}

func (s *stubSessionMaintainer) SessionMaintenanceRescue(context.Context, string, string, bool) ([]sessionmaintenance.RescueResult, error) {
	return nil, nil
}

func (s *stubSessionMaintainer) SessionMaintenanceRestore(context.Context, string, string, bool) ([]sessionmaintenance.RestoreResult, error) {
	return nil, nil
}

func TestRouterApprovalSeparatesActionsWithinDecision(t *testing.T) {
	creator := &recordingTaskApprovalCreator{}
	svc := &ActivityService{approvalCreator: creator}
	task := Task{ID: "task", RootID: "root"}
	a := RouterAction{Kind: RouterActionSessionMaintenance, MaintenanceAction: "rescue", SessionKey: "one", Confirm: true}
	b := a
	b.Seq = 1
	b.SessionKey = "two"
	repeat := a
	repeat.Seq = 2
	d := &RouterDecision{ID: "decision", Actions: []RouterAction{a, b, repeat}}
	key := func(action RouterAction) string {
		if err := svc.requestRouterActionApproval(t.Context(), d, task, action); err != nil {
			t.Fatal(err)
		}
		return creator.request.DecisionID
	}
	first, second := key(a), key(b)
	if first == second || first != key(repeat) || key(b) != second {
		t.Fatalf("approval keys: %q %q", first, second)
	}
}
