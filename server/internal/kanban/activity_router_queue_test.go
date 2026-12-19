package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestActivityRouterQueueUnavailable(t *testing.T) {
	for _, choice := range []string{CommentWorkflowChoiceEmpty, CommentWorkflowChoiceSpecified, CommentWorkflowChoiceDisabled} {
		t.Run(choice, func(t *testing.T) {
			f := newRouteFixture(t, RouterModeRoute)
			f.activity.router = nil
			version := "v1"
			user, agent, err := f.activity.CreateUserActivityWithSelection(t.Context(), "task-1", "请先检查", choice, &version, TurnSelection{Agent: "worker"})
			if !errors.Is(err, ErrRouterUnavailable) || user == nil || agent != nil {
				t.Fatalf("user=%v agent=%v err=%v", user != nil, agent != nil, err)
			}
			rows, err := f.store.MessageQueue().ListPending(t.Context(), "task-1")
			if err != nil || len(rows) != 1 || rows[0].IdempotencyKey != "comment:"+user.ID || rows[0].TargetKind != MessageTargetRouter || activityTurnAgent(user) != "worker" || user.WorkflowVersionID != workflowVersionOf(choice, &version) {
				t.Fatalf("queue=%v err=%v", rows, err)
			}
		})
	}
}

// Exercise the execution layer after an explicit routing choice. These tests
// check worker lifecycle and configuration, not the public message ingress.
func (s *ActivityService) startSelectedExecution(ctx context.Context, id, body, choice string, version *string, selection TurnSelection) (*TaskActivity, *TaskActivity, error) {
	task, err := s.tasks.GetTask(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	user, err := s.insertUserActivity(ctx, task, body, choice, workflowVersionOf(choice, version), "", "", selection)
	if err != nil {
		return nil, nil, err
	}
	agent, err := s.dispatchLegacyActivity(ctx, task, user, version, nil)
	return user, agent, err
}

func TestRouterRecoverQueuedFIFO(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	f.svc.SetRouterAgent(nil)
	for _, body := range []string{"first-request", "second-request"} {
		if _, _, err := f.activity.CreateUserActivity(t.Context(), "task-1", body, CommentWorkflowChoiceEmpty, nil); !errors.Is(err, ErrRouterUnavailable) {
			t.Fatal(err)
		}
	}
	f.agent.calls = []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "收到"}}}
	f.svc.SetRouterAgent(f.agent)
	for range 2 {
		if err := f.router.recoverQueuedMessages(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	waitRouterLaneIdle(t, f.router, "task-1", false)
	rows, err := f.store.MessageQueue().ListPending(t.Context(), "task-1")
	if err != nil || len(rows) != 0 {
		t.Fatalf("pending=%v err=%v", rows, err)
	}
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	if len(f.agent.prompts) != 2 || !strings.Contains(f.agent.prompts[0], "first-request") || !strings.Contains(f.agent.prompts[1], "second-request") {
		t.Fatalf("Router did not receive exactly two ordered turns, count=%d", len(f.agent.prompts))
	}
}

func TestRouterInstructionSurvivesServiceReopen(t *testing.T) {
	svc, root := newTestService(t, &fakeRunner{})
	detail, err := svc.CreateTask(t.Context(), CreateTaskInput{RootID: root.ID, Input: "recover-first-message"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := NewService(testRoots{root: root})
	restarted.SetWriterGate(NewWriterGate())
	restarted.SetRouterConfig(RouterConfig{Mode: RouterModeRoute})
	agent := &scriptedRouterAgent{calls: []scriptedRouterCall{{tool: "router_message_user", args: map[string]any{"body": "收到"}}}}
	restarted.SetRouterAgent(agent)
	reopened, err := restarted.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	rs := restarted.RouterServiceForRoot(root.ID)
	defer rs.Close()
	if err := rs.recoverQueuedMessages(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, rs, detail.Task.ID, false)
	if err := rs.recoverQueuedMessages(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitRouterLaneIdle(t, rs, detail.Task.ID, false)
	rows, err := reopened.MessageQueue().ListPending(t.Context(), detail.Task.ID)
	if err != nil || len(rows) != 0 {
		t.Fatalf("pending=%v err=%v", rows, err)
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	if len(agent.prompts) != 1 || !strings.Contains(agent.prompts[0], "recover-first-message") {
		t.Fatalf("turns=%d", len(agent.prompts))
	}
}
