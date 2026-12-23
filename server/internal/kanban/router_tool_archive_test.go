package kanban

import (
	"context"
	"testing"
	"time"
)

func TestRouterArchiveCurrentTask(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	s, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	task := seedArchiveTask(t, s.tasks, "t1", StatusSuccess, time.Now(), time.Now().Format(time.RFC3339Nano))
	task.RootID = root.ID
	for _, kind := range []RouterActionKind{RouterActionArchiveTask, RouterActionUnarchiveTask} {
		env := routerToolEnv{brief: &SituationBrief{Task: RouterBriefTask{ID: task.ID, Status: task.Status}}, collector: newRouterTurnCollector(RouterConfig{})}
		tool := env.archiveTaskTool(kind, "")
		if _, err := tool.Handler(ctx, []byte(`{"task_id":"other"}`)); err == nil {
			t.Fatal("accepted target override")
		}
		if _, err := tool.Handler(ctx, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		actions := env.collector.snapshot()
		if err := validateRouterActions(env.brief, actions, RouterConfig{}.Normalized()); err != nil {
			t.Fatal(err)
		}
		if RouterActionNeedsApproval(actions[0]) || !RouterActionAllowedWithoutUserMessage(kind) {
			t.Fatal("unexpected gate")
		}
		if err := s.applyRouteActionKind(ctx, &RouterDecision{}, task, nil, &routeApplyState{}, actions[0]); err != nil {
			t.Fatal(err)
		}
		got, err := s.tasks.GetTask(ctx, task.ID)
		if err != nil || (got.ArchivedAt != "") != (kind == RouterActionArchiveTask) {
			t.Fatalf("%s archive=%q error=%v", kind, got.ArchivedAt, err)
		}
	}
}
