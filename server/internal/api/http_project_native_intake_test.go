package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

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
