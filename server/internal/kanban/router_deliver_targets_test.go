package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// 两个活动节点时，显式 node_id 把留言投给指定的那个；不再要求「恰好一个」。
func TestDeliverToolRecordsExplicitTargetNode(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-deliver-target", "run-deliver-target", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	collector := callDeliverTool(t, store, briefFor(t, store, run.TaskID), map[string]any{
		"body": "只给 review 看", "reason": "分支留言", "node_id": "review",
	})
	actions := collector.snapshot()
	if len(actions) != 1 || actions[0].Kind != RouterActionDeliver {
		t.Fatalf("actions = %#v, want one deliver", actions)
	}
	if actions[0].NodeID != "review" || actions[0].Broadcast {
		t.Fatalf("action = %#v, want node_id=review and no broadcast", actions[0])
	}
}

// 显式 broadcast 被记录在动作上；不能靠“没写目标”隐式推断。
func TestDeliverToolRecordsExplicitBroadcast(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-deliver-broadcast", "run-deliver-broadcast", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	collector := callDeliverTool(t, store, briefFor(t, store, run.TaskID), map[string]any{
		"body": "两边都要知道", "reason": "广播", "broadcast": true,
	})
	actions := collector.snapshot()
	if len(actions) != 1 || actions[0].Kind != RouterActionDeliver || !actions[0].Broadcast {
		t.Fatalf("actions = %#v, want one broadcast deliver", actions)
	}
}

func TestDeliverToolRejectsUnknownTargetNode(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-deliver-ghost", "run-deliver-ghost", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	_, err := callDeliverToolE(t, store, briefFor(t, store, run.TaskID), map[string]any{
		"body": "给不存在的节点", "reason": "错误目标", "node_id": "ghost",
	})
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("err = %v, want the unknown target to be named", err)
	}
}

func TestDeliverToolRejectsTargetAndBroadcastTogether(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-deliver-both", "run-deliver-both", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	_, err := callDeliverToolE(t, store, briefFor(t, store, run.TaskID), map[string]any{
		"body": "两个都想", "reason": "冲突参数", "node_id": "build", "broadcast": true,
	})
	if err == nil || !strings.Contains(err.Error(), "node_id") || !strings.Contains(err.Error(), "broadcast") {
		t.Fatalf("err = %v, want an explicit conflict between node_id and broadcast", err)
	}
}

// 广播在写任何一条之前先验全体目标：有一个活动节点还没会话就整体拒绝。
func TestDeliverToolBroadcastRejectsSessionlessTarget(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-deliver-nosess", "run-deliver-nosess", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	startWorkflowNodeWithoutSession(t, store, run.ID, "review")
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	_, err := callDeliverToolE(t, store, briefFor(t, store, run.TaskID), map[string]any{
		"body": "两边都要知道", "reason": "广播", "broadcast": true,
	})
	if err == nil || !strings.Contains(err.Error(), "会话") {
		t.Fatalf("err = %v, want the session-less target to block the broadcast", err)
	}
}

// 重放校验（validateRouterActions）必须与工具层同口径：多活动节点无目标仍拒绝，
// 而且错误要告诉 Router 两个合法出口。
func TestValidateRouterActionsRequiresTargetOrBroadcastWhenSeveralActive(t *testing.T) {
	brief := &SituationBrief{ActiveExecution: &RouterBriefExecution{CurrentNodes: []RouterBriefNode{
		{NodeID: "build", Kind: NodeKindAgent, SessionPresent: true},
		{NodeID: "review", Kind: NodeKindAgent, SessionPresent: true},
	}}}
	err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionDeliver, Body: "x"}}, RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "node_id") || !strings.Contains(err.Error(), "broadcast") {
		t.Fatalf("err = %v, want target-or-broadcast guidance", err)
	}
}

func TestValidateRouterActionsAllowsTargetedAndBroadcastDeliver(t *testing.T) {
	brief := &SituationBrief{ActiveExecution: &RouterBriefExecution{CurrentNodes: []RouterBriefNode{
		{NodeID: "build", Kind: NodeKindAgent, SessionPresent: true},
		{NodeID: "review", Kind: NodeKindAgent, SessionPresent: true},
	}}}
	for _, action := range []RouterAction{
		{Kind: RouterActionDeliver, Body: "x", NodeID: "review"},
		{Kind: RouterActionDeliver, Body: "x", Broadcast: true},
	} {
		if err := validateRouterActions(brief, []RouterAction{action}, RouterConfig{}.Normalized()); err != nil {
			t.Fatalf("action %#v: %v", action, err)
		}
	}
}

func TestValidateRouterActionsRejectsBroadcastWithSessionlessNode(t *testing.T) {
	brief := &SituationBrief{ActiveExecution: &RouterBriefExecution{CurrentNodes: []RouterBriefNode{
		{NodeID: "build", Kind: NodeKindAgent, SessionPresent: true},
		{NodeID: "review", Kind: NodeKindAgent, SessionPresent: false},
	}}}
	err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionDeliver, Body: "x", Broadcast: true}}, RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "review") {
		t.Fatalf("err = %v, want the session-less target named", err)
	}
}

// 广播把同一留言落到每个活动节点：源留言标记 consumed，每个目标各有一条隐藏
// 副本（continue_requests 的主键不允许一行绑两次）。
func TestDeliverActivityToActiveNodesBroadcastFansOutToEverySession(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-fanout-task", "wf-fanout-run", workflowCommentTestGraph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	review := startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	postTestComment(t, store, run.TaskID, "c-fanout", "请各自继续", "")

	reqs, err := store.DeliverActivityToActiveNodes(ctx, run.TaskID, "c-fanout", nil, true)
	if err != nil {
		t.Fatalf("DeliverActivityToActiveNodes: %v", err)
	}
	got := map[string]ContinueRequest{}
	for _, req := range reqs {
		got[req.NodeRunID] = req
	}
	if len(reqs) != 2 || got[build.ID].SessionKey != "sess-build" || got[review.ID].SessionKey != "sess-review" {
		t.Fatalf("deliveries = %#v, want one per active node", reqs)
	}
	for _, req := range reqs {
		if req.Status != ContinueRequestQueued || req.RequestID == "c-fanout" || req.CommentID == "c-fanout" {
			t.Fatalf("fan-out request = %#v, want its own queued copy", req)
		}
	}

	all, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("continue_requests = %#v, want source + two copies", all)
	}
	for _, req := range all {
		if req.CommentID == "c-fanout" && req.Status != ContinueRequestConsumed {
			t.Fatalf("source request = %#v, want consumed", req)
		}
	}
	if hidden := countHiddenActivities(t, store, run.TaskID); hidden != 2 {
		t.Fatalf("hidden activities = %d, want the two copies only", hidden)
	}
}

// 广播的校验与写入在同一事务里：目标集合不合法时不留任何半截副本。
func TestDeliverActivityToActiveNodesBroadcastWritesNothingWhenTargetInvalid(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-fanout-bad-task", "wf-fanout-bad-run", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	startWorkflowNodeWithoutSession(t, store, run.ID, "review")
	postTestComment(t, store, run.TaskID, "c-fanout-bad", "请各自继续", "")

	if _, err := store.DeliverActivityToActiveNodes(ctx, run.TaskID, "c-fanout-bad", nil, true); !errors.Is(err, ErrCommentTargetNotActive) {
		t.Fatalf("err = %v, want ErrCommentTargetNotActive", err)
	}
	all, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(all) != 1 || all[0].Status != ContinueRequestQueued {
		t.Fatalf("continue_requests = %#v, want the source untouched", all)
	}
	if hidden := countHiddenActivities(t, store, run.TaskID); hidden != 0 {
		t.Fatalf("hidden activities = %d, want none", hidden)
	}
}

func TestDeliverActivityToActiveNodesTargetsOneNode(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-target-task", "wf-target-run", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	review := startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	postTestComment(t, store, run.TaskID, "c-target", "只给 review", "")

	reqs, err := store.DeliverActivityToActiveNodes(ctx, run.TaskID, "c-target", []string{"review"}, false)
	if err != nil {
		t.Fatalf("DeliverActivityToActiveNodes: %v", err)
	}
	if len(reqs) != 1 || reqs[0].NodeRunID != review.ID || reqs[0].SessionKey != "sess-review" {
		t.Fatalf("deliveries = %#v, want only review", reqs)
	}
	if reqs[0].CommentID != "c-target" {
		t.Fatalf("targeted delivery = %#v, want the source comment bound (no copy)", reqs[0])
	}
	if hidden := countHiddenActivities(t, store, run.TaskID); hidden != 0 {
		t.Fatalf("hidden activities = %d, want none for a targeted delivery", hidden)
	}
}

// 重放收敛：同一广播执行两次不会产生第三、第四条副本。
func TestDeliverActivityToActiveNodesBroadcastIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-fanout-once-task", "wf-fanout-once-run", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	postTestComment(t, store, run.TaskID, "c-fanout-once", "请各自继续", "")

	first, err := store.DeliverActivityToActiveNodes(ctx, run.TaskID, "c-fanout-once", nil, true)
	if err != nil {
		t.Fatalf("first delivery: %v", err)
	}
	second, err := store.DeliverActivityToActiveNodes(ctx, run.TaskID, "c-fanout-once", nil, true)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(first) != len(second) {
		t.Fatalf("replay deliveries = %#v, want the same %d targets", second, len(first))
	}
	all, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("continue_requests = %#v, want no extra copies after replay", all)
	}
}

// applier 层：broadcast 决策执行时必须真的把同一句话送进每个活动节点的会话，
// 而不是只在校验层放行、执行时又退回单目标。
func TestApplyRouteDeliverBroadcastReachesEveryActiveNodeSession(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-apply-broadcast", "run-apply-broadcast", twoAgentGraph())
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	startWorkflowAgentNode(t, store, run.ID, "verify", "sess-verify")
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("activity service: %v", err)
	}
	user, err := activity.QueueUserActivity(ctx, run.TaskID, "两边同步看", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("QueueUserActivity: %v", err)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	reply := activity.newAgentActivity(task, CommentWorkflowChoiceEmpty)
	if err := activity.activities.Insert(ctx, reply); err != nil {
		t.Fatalf("insert placeholder: %v", err)
	}
	decision := &RouterDecision{
		ID: "decision-apply-broadcast", TaskID: run.TaskID, RootID: root.ID, TurnID: "msg:" + user.ID,
		UserActivityID: user.ID, PlaceholderActivityID: reply.ID, Status: RouterDecisionApplying,
		TriggerKind: RouterTriggerUserMessage,
		Actions: []RouterAction{{
			Seq: 0, Kind: RouterActionDeliver, Body: "两边同步看", Broadcast: true,
		}},
	}
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	steered := map[string]string{}
	activity.SetWorkflowCommentSteerer(func(_ context.Context, in WorkflowCommentSteerInput) (WorkflowCommentSteerReceipt, error) {
		steered[in.SessionKey] = in.Body
		return WorkflowSteerConfirmed, nil
	})
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	if len(steered) != 2 {
		t.Fatalf("steered sessions = %#v, want both active nodes", steered)
	}
	for _, key := range []string{"sess-execute", "sess-verify"} {
		if steered[key] != "两边同步看" {
			t.Fatalf("session %q got %q, want the broadcast body", key, steered[key])
		}
	}
	// 两个目标各一条隐藏副本，加上被收起的同步占位。
	if hidden := countHiddenActivities(t, store, run.TaskID); hidden != 3 {
		t.Fatalf("hidden activities = %d, want 2 copies + 1 placeholder", hidden)
	}
}

func callDeliverTool(t *testing.T, store *TaskStore, brief *SituationBrief, args map[string]any) *routerTurnCollector {
	t.Helper()
	collector, err := callDeliverToolE(t, store, brief, args)
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	return collector
}

func callDeliverToolE(t *testing.T, store *TaskStore, brief *SituationBrief, args map[string]any) (*routerTurnCollector, error) {
	t.Helper()
	collector := newRouterTurnCollector(RouterConfig{})
	var spec *RouterToolSpec
	env := &routerToolEnv{store: store, brief: brief, collector: collector}
	for _, candidate := range env.tools() {
		if candidate.Name == "router_deliver_to_active_run" {
			spec = &candidate
		}
	}
	if spec == nil {
		t.Fatal("router_deliver_to_active_run is not exposed")
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	_, err = spec.Handler(context.Background(), raw)
	return collector, err
}

// startWorkflowNodeWithoutSession 复刻「已 claim、已 begin、会话还没绑定」的窗口。
func startWorkflowNodeWithoutSession(t *testing.T, store *TaskStore, runID, nodeID string) NodeRun {
	t.Helper()
	ctx := context.Background()
	nr := NodeRun{ID: workflowNodeRunID(runID, nodeID, "", 0, 1), RunID: runID, NodeID: nodeID, Attempt: 1, Status: NodeRunQueued}
	claimed, won, err := store.ClaimWorkflowNodeRun(ctx, nr)
	if err != nil || !won {
		t.Fatalf("ClaimWorkflowNodeRun(%s) won=%v err=%v", nodeID, won, err)
	}
	if err := store.BeginWorkflowNodeRun(ctx, claimed, store.now().UTC()); err != nil {
		t.Fatalf("BeginWorkflowNodeRun(%s): %v", nodeID, err)
	}
	return claimed
}

func countHiddenActivities(t *testing.T, store *TaskStore, taskID string) int {
	t.Helper()
	var n int
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM task_activities WHERE task_id=? AND hidden=1`, taskID).Scan(&n); err != nil {
		t.Fatalf("count hidden activities: %v", err)
	}
	return n
}