package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
)

func TestProjectNativeIntakeRetryReusesPostedProposal(t *testing.T) {
	f := newGovernanceFixture(t)
	ctx := context.Background()
	f.handler.AppContext.runtimeUserID = "user-1"
	f.svc.SetApprovalUserProvider(func() string { return "user-1" })
	ref := projectref.ProjectRef{NodeID: "home", RootID: f.root.ID, RootInstance: "retry-instance", ProjectID: "retry-project", Revision: 1}
	main, err := f.svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: f.root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	c := &PilotControl{}
	c.Workspace = func(context.Context, string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: f.root.ID, Enabled: true, Active: true, Ready: true, Main: main}, nil
	}
	calls := 0
	c.Snapshot = func(_ context.Context, route kanban.ProjectTaskRoute) (PilotSnapshot, error) {
		return PilotSnapshot{Active: true, AdapterReady: true, Propose: func(ctx context.Context, instruction string) error {
			calls++
			body := fmt.Sprintf("请为当前任务 task_id=%s 提出工作流。只向 router_start_runflow 提交该任务，根据实际回执继续。任务要求如下。\n%s", route.TaskID, instruction)
			_, _, err := f.svc.PostProjectDialogMessage(ctx, kanban.ProjectDialogMessageInput{RootID: main.RootID, Ref: main.Ref, OwnerID: main.OwnerID, ContextKey: main.ContextKey, Origin: kanban.ProjectDialogOriginUser, Source: "pilot", Timeline: "task-" + route.TaskID, ClientMessageID: "pilot-retry", Body: body})
			if err != nil {
				return err
			}
			return errors.New("injected failure after durable proposal")
		}}, nil
	}
	f.handler.AppContext.ProjectPilotControl = c
	intake := c.DialogTaskIntake(f.handler.AppContext)
	ctx = kanban.WithProjectTaskSplit(ctx, kanban.ProjectTaskSplit{MessageID: "request", Sequence: 0, Goal: "goal"})
	first, err := intake(ctx, main, "name", "body", func() error { return nil })
	if err == nil || first == "" {
		t.Fatalf("first=%s err=%v", first, err)
	}
	second, err := intake(ctx, main, "name", "body", func() error { return nil })
	if err != nil || first != second || calls != 1 {
		t.Fatalf("retry=%s err=%v proposals=%d", second, err, calls)
	}
	third, err := intake(ctx, main, "name", "body", func() error { return nil })
	if err != nil || first != third || calls != 1 {
		t.Fatalf("completed replay=%s err=%v proposals=%d", third, err, calls)
	}
}

func TestLocalPeerWriteRechecksSourceAndTarget(t *testing.T) {
	f := newGovernanceFixture(t)
	ctx := context.Background()
	f.handler.AppContext.runtimeUserID = "user-1"
	f.svc.SetApprovalUserProvider(func() string { return "user-1" })
	ref := projectref.ProjectRef{NodeID: "home", RootID: f.root.ID, RootInstance: "peer-local", ProjectID: "peer-target", Revision: 1}
	main, err := f.svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: f.root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	c := &PilotControl{}
	c.Workspace = func(context.Context, string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: f.root.ID, Main: main, Ready: true, Active: true, Enabled: true}, nil
	}
	count := 0
	c.Snapshot = func(_ context.Context, _ kanban.ProjectTaskRoute) (PilotSnapshot, error) {
		return PilotSnapshot{Propose: func(context.Context, string) error { count++; return nil }}, nil
	}
	f.handler.AppContext.ProjectPilotControl = c
	targetStopped := false
	f.handler.ProjectPeerStatusRecheck = func(_ context.Context, got projectref.ProjectRef) error {
		if got != ref || targetStopped {
			return errors.New("target stopped or changed")
		}
		return nil
	}
	cmd := projectPeerCommand{Root: f.root.ID, Ref: ref, Action: agentgw.ActionProjectRouterCreate, Write: &kanban.ProjectPeerWrite{Name: "one", Input: "original", RequestID: "request"}}
	checks := 0
	check := func(context.Context) error { checks++; return nil }
	first, err := f.handler.executeLocalProjectPeer(ctx, c, cmd, check)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.handler.executeLocalProjectPeer(ctx, c, cmd, check)
	if err != nil || !bytes.Equal(first, second) || count != 1 || checks < 2 {
		t.Fatalf("replay=%s %s count=%d checks=%d err=%v", first, second, count, checks, err)
	}
	if _, err = f.handler.executeLocalProjectPeer(ctx, c, cmd, func(context.Context) error { return errors.New("revoked") }); err == nil {
		t.Fatal("revoked source accepted")
	}
	targetStopped = true
	if _, err = f.handler.executeLocalProjectPeer(ctx, c, cmd, check); err == nil {
		t.Fatal("stopped target accepted")
	}
	targetStopped = false
	cmd.Ref.Revision++
	if _, err = f.handler.executeLocalProjectPeer(ctx, c, cmd, check); err == nil {
		t.Fatal("changed target accepted")
	}
}

func TestProjectDialogOrdinaryIntakeDoesNotPropose(t *testing.T) {
	f := newGovernanceFixture(t)
	ctx := context.Background()
	f.handler.AppContext.runtimeUserID = "user-1"
	f.svc.SetApprovalUserProvider(func() string { return "user-1" })
	runs := make(ordinaryWorker, 2)
	f.svc.SetWorkflowNodeRunner(runs)
	ref := projectref.ProjectRef{NodeID: "home", RootID: f.root.ID, RootInstance: "ordinary-instance", ProjectID: "ordinary-project", Revision: 1}
	main, err := f.svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: f.root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	c := &PilotControl{}
	c.Workspace = func(context.Context, string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: f.root.ID, Main: main, Ready: true, Active: true, Enabled: true}, nil
	}
	c.Snapshot = func(context.Context, kanban.ProjectTaskRoute) (PilotSnapshot, error) {
		t.Fatal("ordinary launch entered proposal")
		return PilotSnapshot{}, nil
	}
	f.handler.AppContext.ProjectPilotControl = c
	split := kanban.ProjectTaskSplit{MessageID: "ordinary", Goal: "subset", Launch: "ordinary", Agent: "codex", Model: "gpt-6.1-terra"}
	call := kanban.WithProjectTaskSplit(ctx, split)
	intake := c.DialogTaskIntake(f.handler.AppContext)
	id, err := intake(call, main, "task", "original", func() error { return nil })
	if err != nil || id == "" {
		t.Fatalf("id=%s err=%v", id, err)
	}
	again, err := intake(call, main, "task", "original", func() error { return nil })
	if err != nil || again != id {
		t.Fatalf("replay=%s err=%v", again, err)
	}
	receipt, ok, err := f.svc.OrdinaryLaunchReceipt(ctx, f.root.ID, id)
	if err != nil || !ok || !strings.Contains(receipt.Body, "original") || !strings.Contains(receipt.Body, "subset") {
		t.Fatalf("receipt=%+v ok=%v err=%v", receipt, ok, err)
	}
}

func TestProjectOrdinaryIntakeRechecksBeforeLaunch(t *testing.T) {
	f := newGovernanceFixture(t)
	ctx := context.Background()
	f.handler.AppContext.runtimeUserID = "user-1"
	f.svc.SetApprovalUserProvider(func() string { return "user-1" })
	ref := projectref.ProjectRef{NodeID: "home", RootID: f.root.ID, RootInstance: "revoke-instance", ProjectID: "revoke-project", Revision: 1}
	main, err := f.svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: f.root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	c := &PilotControl{Workspace: func(context.Context, string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: f.root.ID, Main: main, Ready: true, Active: true, Enabled: true}, nil
	}, Snapshot: func(context.Context, kanban.ProjectTaskRoute) (PilotSnapshot, error) {
		t.Fatal("unexpected proposal")
		return PilotSnapshot{}, nil
	}}
	f.handler.AppContext.ProjectPilotControl = c
	call := kanban.WithProjectTaskSplit(ctx, kanban.ProjectTaskSplit{MessageID: "revoke", Launch: "ordinary"})
	checks := 0
	id, err := c.DialogTaskIntake(f.handler.AppContext)(call, main, "task", "original", func() error {
		checks++
		if checks > 1 {
			return errors.New("revoked")
		}
		return nil
	})
	if id == "" || err == nil || checks != 2 {
		t.Fatalf("id=%s err=%v checks=%d", id, err, checks)
	}
	f.svc.SetWorkflowNodeRunner(make(ordinaryWorker, 2))
	if _, err := f.svc.RecoverOnStartupForRoot(ctx, f.root.ID, nil); err != nil {
		t.Fatal(err)
	}
	_, ok, err := f.svc.OrdinaryLaunchReceipt(ctx, f.root.ID, id)
	if err != nil || ok {
		t.Fatalf("launch after revocation and restart: %v %v", ok, err)
	}
	replay, err := c.DialogTaskIntake(f.handler.AppContext)(call, main, "task", "original", func() error { return nil })
	if err != nil || replay != id {
		t.Fatalf("authorized retry id=%s err=%v", replay, err)
	}
	_, ok, err = f.svc.OrdinaryLaunchReceipt(ctx, f.root.ID, id)
	if err != nil || !ok {
		t.Fatalf("authorized retry missing receipt: %v %v", ok, err)
	}
}
