package mindfs

import (
	"context"
	"strings"
	"sync"
	"testing"
)

type fakeCardNotifier struct {
	mu      sync.Mutex
	notices []CardNotice
	err     error
}

func (f *fakeCardNotifier) NotifyCard(_ context.Context, n CardNotice) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notices = append(f.notices, n)
	return f.err
}

func (f *fakeCardNotifier) byKind(kind string) []CardNotice {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []CardNotice
	for _, n := range f.notices {
		if n.Kind == kind {
			out = append(out, n)
		}
	}
	return out
}

// A waiting human gate is a decision a person must make away from the
// keyboard, so it becomes exactly one card — and advancing the same run
// again must not make a second one.
func TestHumanGateWaitingNotifiesCardOnce(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "gate", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "执行上线"}},
		},
		Edges: []WorkflowEdge{{From: "gate", To: "build"}},
	}
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-card-gate-task", "wf-card-gate-run", graph)
	notifier := &fakeCardNotifier{}
	svc.SetCardNotifier(notifier)
	svc.SetWorkflowNodeRunner(newRuntimeRunner(0))

	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	gate := notifier.byKind(CardKindGate)
	if len(gate) != 1 {
		t.Fatalf("gate notices = %+v", gate)
	}
	row, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := "gate-" + row.ID; gate[0].ID != want {
		t.Fatalf("card id = %q, want %q", gate[0].ID, want)
	}
	if gate[0].TaskID != run.TaskID || gate[0].WorkflowNodeID != "gate" || gate[0].Prompt != "确认可以上线" {
		t.Fatalf("notice = %+v", gate[0])
	}
	if len(gate[0].Options) != 2 || gate[0].Options[0] != "批准" || gate[0].Options[1] != "驳回" {
		t.Fatalf("options = %v", gate[0].Options)
	}

	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("second AdvanceRunflow: %v", err)
	}
	if got := notifier.byKind(CardKindGate); len(got) != 1 {
		t.Fatalf("gate notified twice: %+v", got)
	}
}

// A Router question stops the task until someone answers; the card carries
// the question's activity id so a click can be written back to it.
func TestRouterAskUserNotifiesCard(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	notifier := &fakeCardNotifier{}
	f.svc.SetCardNotifier(notifier)
	activity, err := f.svc.ActivityServiceForRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_ask_user",
		args: map[string]any{"question": "要改哪个登录入口？", "options": []any{"Web", "App"}},
	}}
	ctx := context.Background()
	_, _, err = activity.CreateUserActivity(ctx, "task-1", "改登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	f.waitDecision(t, RouterDecisionApplied)

	asks, err := openRouterQuestionAsks(t, f, "task-1")
	if err != nil {
		t.Fatalf("open router asks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("open router asks = %d, want 1", len(asks))
	}
	ask := notifier.byKind(CardKindAsk)
	if len(ask) != 1 {
		t.Fatalf("ask notices = %+v", ask)
	}
	if want := "ask-" + asks[0].ID; ask[0].ID != want {
		t.Fatalf("card id = %q, want %q", ask[0].ID, want)
	}
	if ask[0].QuestionID != asks[0].ID || !strings.Contains(ask[0].Prompt, "要改哪个登录入口") {
		t.Fatalf("notice = %+v", ask[0])
	}
	if len(ask[0].Options) != 2 || ask[0].Options[0] != "Web" {
		t.Fatalf("options = %v", ask[0].Options)
	}
}

// Only terminal states are worth a notification. waiting_user is the normal
// "your turn" state and already shows in the UI; notifying it would page
// someone on every single turn.
func TestTerminalTaskNotifiesNoticeButWaitingUserDoesNot(t *testing.T) {
	ctx := context.Background()
	_, svc, run, root := newWorkflowCommentFixture(t, "wf-card-notice-task", "wf-card-notice-run", workflowCommentTestGraph)
	notifier := &fakeCardNotifier{}
	svc.SetCardNotifier(notifier)

	if _, err := svc.setTaskStatus(ctx, root.ID, run.TaskID, StatusPending, "waiting", "等人回话", false); err != nil {
		t.Fatalf("setTaskStatus(waiting_user): %v", err)
	}
	if got := notifier.byKind(CardKindNotice); len(got) != 0 {
		t.Fatalf("waiting_user produced a notice: %+v", got)
	}

	if _, err := svc.setTaskStatus(ctx, root.ID, run.TaskID, StatusSuccess, "completed", "全部节点通过", true); err != nil {
		t.Fatalf("setTaskStatus(success): %v", err)
	}

	if got := notifier.byKind(CardKindNotice); len(got) != 0 {
		t.Fatalf("success should be quiet: %+v", got)
	}
	if _, err := svc.setTaskStatus(ctx, root.ID, run.TaskID, StatusSuccess, "completed", "全部节点通过", true); err != nil {
		t.Fatalf("second setTaskStatus: %v", err)
	}
	if got := notifier.byKind(CardKindNotice); len(got) != 0 {
		t.Fatalf("repeated completion should be quiet: %+v", got)
	}
}

// A channel failure must never surface as a task error: Feishu being down is
// not a reason for a workflow to fail.
func TestCardNotifierFailureDoesNotFailTaskMove(t *testing.T) {
	ctx := context.Background()
	_, svc, run, root := newWorkflowCommentFixture(t, "wf-card-err-task", "wf-card-err-run", workflowCommentTestGraph)
	svc.SetCardNotifier(&fakeCardNotifier{err: context.DeadlineExceeded})
	if _, err := svc.setTaskStatus(ctx, root.ID, run.TaskID, StatusSuccess, "completed", "done", true); err != nil {
		t.Fatalf("notifier failure leaked into task move: %v", err)
	}
}

// 驳回 gate 会直接把任务判成取消，这条路不走 setTaskStatus —— 少了这里的通知，
// 在飞书上点「驳回」的人只会看到卡片变成「已处理」，然后什么也不会再收到。
func TestGateRejectNotifiesCancelledNotice(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "gate", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "执行上线"}},
		},
		Edges: []WorkflowEdge{{From: "gate", To: "build"}},
	}
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-card-reject-task", "wf-card-reject-run", graph)
	notifier := &fakeCardNotifier{}
	svc.SetCardNotifier(notifier)
	svc.SetWorkflowNodeRunner(newRuntimeRunner(0))
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	if _, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "reject", "", ""); err != nil {
		t.Fatalf("reject: %v", err)
	}

	if got := notifier.byKind(CardKindNotice); len(got) != 0 {
		t.Fatalf("gate rejection cancellation should be quiet: %+v", got)
	}
}

// 取消同样绕开 setTaskStatus：任务在飞书里被叫停之后，发起人必须收到一条
// 明确的「已取消」，而不是自己回页面里找。
func TestCancelRunflowNotifiesCancelledNotice(t *testing.T) {
	ctx := context.Background()
	_, svc, run, root := newWorkflowCommentFixture(t, "wf-card-cancel-task", "wf-card-cancel-run", workflowCommentTestGraph)
	notifier := &fakeCardNotifier{}
	svc.SetCardNotifier(notifier)
	if err := svc.CancelRunflow(ctx, root.ID, run.TaskID, "用户取消"); err != nil {
		t.Fatalf("CancelRunflow: %v", err)
	}

	if got := notifier.byKind(CardKindNotice); len(got) != 0 {
		t.Fatalf("cancellation should be quiet: %+v", got)
	}
	if err := svc.CancelRunflow(ctx, root.ID, run.TaskID, "用户取消"); err != nil {
		t.Fatalf("second CancelRunflow: %v", err)
	}
	if got := notifier.byKind(CardKindNotice); len(got) != 0 {
		t.Fatalf("repeated cancellation should be quiet: %+v", got)
	}
}

func TestCardNoticePolicyKeepsOnlyActionableTerminalNotices(t *testing.T) {
	cases := []struct {
		name   string
		notice CardNotice
		want   bool
	}{
		{"success notice", CardNotice{Kind: CardKindNotice, Status: StatusSuccess}, false},
		{"cancel notice", CardNotice{Kind: CardKindNotice, Status: StatusCancelled}, false},
		{"failure notice", CardNotice{Kind: CardKindNotice, Status: "fail"}, true},
		{"approval gate", CardNotice{Kind: CardKindGate, Status: StatusSuccess}, true},
		{"question", CardNotice{Kind: CardKindAsk, Status: StatusSuccess}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldDeliverCardNotice(tc.notice); got != tc.want {
				t.Fatalf("shouldDeliverCardNotice(%+v) = %v, want %v", tc.notice, got, tc.want)
			}
		})
	}
}
