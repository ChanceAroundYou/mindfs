package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWorkflowNodeProjectionRetriesRevisionConflict(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
	}}
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-projection-task", "wf-projection-run", graph)
	build := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
	stale, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	// Another writer (graph edit/loop advance) moves the revision first.
	other, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID fresh: %v", err)
	}
	other.NodeStates = map[string]string{"elsewhere": RunflowNodeSuccess}
	if err := store.SaveRunflow(ctx, other); err != nil {
		t.Fatalf("concurrent SaveRunflow: %v", err)
	}

	if _, err := svc.finishWorkflowNodeAttempt(ctx, store, stale, graph.Nodes[0], build, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, map[string]any{"summary": "ok"}, ""); err != nil {
		t.Fatalf("finishWorkflowNodeAttempt: %v", err)
	}
	reloaded, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.NodeStates["build"] != RunflowNodeSuccess {
		t.Fatalf("node projection lost: %#v", reloaded.NodeStates)
	}
	if reloaded.NodeStates["elsewhere"] != RunflowNodeSuccess {
		t.Fatalf("concurrent writer's field was overwritten: %#v", reloaded.NodeStates)
	}
}

// The driver checks task status at the top of its step. An operator decision
// can still land before this attempt's pending→running transition, so the guard
// must live in the same UPDATE: a terminal task never starts a turn.
func TestBeginRunflowNodeRefusesTerminalTask(t *testing.T) {
	for _, status := range []string{StatusSuccess, StatusCancelled} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			graph := WorkflowDefinition{Nodes: []WorkflowNode{
				{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
			}}
			store, _, run, _ := newWorkflowCommentFixture(t, "wf-guard-task-"+status, "wf-guard-run-"+status, graph)
			nr := RunflowNode{
				ID: runflowNodeID(run.ID, "build", "", 0), RunID: run.ID, NodeID: "build",
				Status: RunflowNodePending,
			}
			claimed, won, err := store.ClaimRunflowNode(ctx, nr)
			if err != nil || !won {
				t.Fatalf("claim won=%v err=%v", won, err)
			}
			if err := store.UpdateTaskStatus(ctx, run.TaskID, status, false); err != nil {
				t.Fatalf("UpdateTaskStatus: %v", err)
			}
			if err := store.BeginRunflowNode(ctx, claimed, time.Now().UTC()); !errors.Is(err, ErrRunflowNodeNotPending) {
				t.Fatalf("BeginRunflowNode on %s err = %v, want ErrRunflowNodeNotPending", status, err)
			}
			row, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0)
			if err != nil || row.Status != RunflowNodePending || !row.StartedAt.IsZero() {
				t.Fatalf("row after refused begin = %#v err=%v, want untouched pending", row, err)
			}
		})
	}
}

// A gate approval wakes the driver and returns promptly even when the
// downstream Agent turn is long-running. The decision is already durable; the
// HTTP/WS caller must not sit on a multi-minute turn. Progress arrives through
// task broadcasts instead.
func TestHumanGateApproveDoesNotBlockOnLongDownstreamTurn(t *testing.T) {
	ctx := context.Background()
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "gate", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
			{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "执行上线"}},
		},
		Edges: []WorkflowEdge{{From: "gate", To: "build"}},
	}
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-gate-slow-task", "wf-gate-slow-run", graph)
	runner := newRuntimeRunner(0)
	runner.release = make(chan struct{})
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}

	requestCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	started := time.Now()
	approved, err := svc.ResolveWorkflowHumanGate(requestCtx, root.ID, run.TaskID, "gate", "approve", "", "")
	if err != nil {
		t.Fatalf("approve with blocking downstream: %v", err)
	}
	if approved.Status != RunflowNodeSuccess {
		t.Fatalf("approved gate = %q, want success", approved.Status)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("approve blocked for %v on a downstream Agent turn", elapsed)
	}
	close(runner.release)
	if err := svc.WaitRunflowIdle(context.Background(), root.ID, run.TaskID); err != nil {
		t.Fatalf("wait idle: %v", err)
	}
}

// Terminal evidence keeps its start stamp. Requeue is the only transition that
// clears it (the next attempt has not begun); cancel/unknown must still record
// when the cancelled turn started.
func TestCancelAndUnknownPreserveRunflowNodeStartedAt(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*TaskStore, RunflowNode) (bool, error)
		want string
	}{
		{"cancel", func(s *TaskStore, n RunflowNode) (bool, error) {
			return s.CancelRunflowNode(context.Background(), n, "operator")
		}, RunflowNodeCancelled},
		{"unknown", func(s *TaskStore, n RunflowNode) (bool, error) {
			return s.MarkRunflowNodeRecoveryPending(context.Background(), n, "ambiguous")
		}, RunflowNodePending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			graph := WorkflowDefinition{Nodes: []WorkflowNode{
				{ID: "build", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现登录页"}},
			}}
			store, _, run, _ := newWorkflowCommentFixture(t, "wf-stamp-task-"+tc.name, "wf-stamp-run-"+tc.name, graph)
			started := startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
			if started.StartedAt.IsZero() {
				t.Fatal("fixture did not record a start time")
			}
			if changed, err := tc.end(store, started); err != nil || !changed {
				t.Fatalf("transition changed=%v err=%v", changed, err)
			}
			row, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0)
			if err != nil || row.Status != tc.want {
				t.Fatalf("row = %#v err=%v, want %s", row, err, tc.want)
			}
			if !row.StartedAt.Equal(started.StartedAt) {
				t.Fatalf("started_at = %v, want preserved %v", row.StartedAt, started.StartedAt)
			}
			if row.FinishedAt.IsZero() {
				t.Fatal("terminal transition must record finished_at")
			}
		})
	}
}

// A task the human already finished must not be resurrected by approving a
// gate that was still waiting. The gate stays historical waiting_user evidence;
// no downstream node is created.
func TestWorkflowHumanGateCannotResurrectTerminalTask(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-gate-terminal", "wf-gate-terminal-run", humanGateGraph())
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	if _, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0); err != nil {
		t.Fatalf("gate node run: %v", err)
	}
	if _, err := svc.Complete(ctx, MoveInput{RootID: root.ID, TaskID: run.TaskID, Reason: "done_by_user"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if _, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "approve", "", ""); !errors.Is(err, ErrRunflowNodeNotActionable) {
		t.Fatalf("approve on terminal task err = %v, want ErrRunflowNodeNotActionable", err)
	}
	gate, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil || gate.Status != RunflowNodePending {
		t.Fatalf("gate after refused approval = %#v err=%v, want waiting_user", gate, err)
	}
	if _, err := store.RunflowNodeByKey(ctx, run.ID, "done", "", 0); err == nil {
		t.Fatal("downstream node was created after terminal-task approval")
	}
}

func humanGateGraph() WorkflowDefinition {
	return WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "gate", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
			{ID: "done", Kind: NodeKindNotify, Params: map[string]any{"message": "已上线"}},
		},
		Edges: []WorkflowEdge{{From: "gate", To: "done"}},
	}
}

// D4: a normal comment never approves the gate; only the dedicated decision
// moves it, once, and repeating that same decision is idempotent.
func TestWorkflowHumanGateRequiresExplicitDecisionAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-gate-task", "wf-gate-run", humanGateGraph())
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	gate, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil || gate.Status != RunflowNodePending {
		t.Fatalf("gate = %#v err=%v, want waiting_user", gate, err)
	}

	req := postTestComment(t, store, run.TaskID, "c1", "同意，继续", "")
	if req.Status != ContinueRequestPendingPhase || req.RunflowNodeID != "" {
		t.Fatalf("comment during gate = %#v, want pending_phase (no implicit approval)", req)
	}
	gate, err = store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil || gate.Status != RunflowNodePending {
		t.Fatalf("normal comment decided the gate: %#v err=%v", gate, err)
	}
	task, _ := store.GetTask(ctx, run.TaskID)
	if task.Status != StatusPending {
		t.Fatalf("task status after comment = %q, want waiting_user", task.Status)
	}

	approved, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "approve", "c1", "")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.Status != RunflowNodeSuccess {
		t.Fatalf("approved gate status = %q, want success", approved.Status)
	}
	task, _ = store.GetTask(ctx, run.TaskID)
	if task.Status != StatusPending {
		t.Fatalf("task after approval = %q, want waiting_user (downstream ran; review before closing)", task.Status)
	}
	downstream, err := store.RunflowNodeByKey(ctx, run.ID, "done", "", 0)
	if err != nil || downstream.Status != RunflowNodeSuccess {
		t.Fatalf("downstream = %#v err=%v, want success", downstream, err)
	}

	dup, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "approve", "c1", "")
	if err != nil || dup.Status != RunflowNodeSuccess {
		t.Fatalf("duplicate approve = %#v err=%v, want idempotent success", dup, err)
	}
	if _, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "reject", "c1", ""); !errors.Is(err, ErrWorkflowHumanGateAlreadyDecided) {
		t.Fatalf("opposite decision err = %v, want ErrWorkflowHumanGateAlreadyDecided", err)
	}
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	approvedEvents := 0
	for _, ev := range events {
		if ev.Type == WorkflowEventHumanApproved {
			approvedEvents++
		}
	}
	if approvedEvents != 1 {
		t.Fatalf("human_approved events = %d, want exactly 1", approvedEvents)
	}

	routerEvents, err := NewRouterStore(store.db).ListEventsByTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	gateEvents := make([]RouterEvent, 0, 2)
	for _, ev := range routerEvents {
		if ev.StepKind == RouterStepKindGate {
			gateEvents = append(gateEvents, ev)
		}
	}
	if len(gateEvents) != 2 {
		t.Fatalf("gate router events = %+v, want waiting and decided evidence", gateEvents)
	}
	var waitingEvent, decidedEvent *RouterEvent
	for i := range gateEvents {
		switch gateEvents[i].Kind {
		case RouterEventGateWaiting:
			waitingEvent = &gateEvents[i]
		case RouterEventGateDecided:
			decidedEvent = &gateEvents[i]
		}
	}
	if waitingEvent == nil || decidedEvent == nil || waitingEvent.StepID != decidedEvent.StepID || decidedEvent.Subtype != "approved" {
		t.Fatalf("gate router events = %+v, want one shared Gate Step ending approved", gateEvents)
	}
	projection, err := ProjectRouterRun(routerEvents)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Steps) != 1 || len(projection.Steps[0].EventIDs) != 2 {
		t.Fatalf("projected Gate Step = %+v, want one Step with waiting and decision events", projection.Steps)
	}
	if projection.Steps[0].EventIDs[0] != waitingEvent.ID || projection.Steps[0].EventIDs[1] != decidedEvent.ID {
		t.Fatalf("projected Gate Step event order = %+v, want waiting then decided", projection.Steps[0].EventIDs)
	}
}

func TestWorkflowHumanGateDecisionRollsBackRouterEvidenceWithDecision(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-gate-rollback-task", "wf-gate-rollback-run", humanGateGraph())
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	gate, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil || gate.Status != RunflowNodePending {
		t.Fatalf("gate = %#v err=%v, want waiting_user", gate, err)
	}
	if _, err := store.db.ExecContext(ctx, `
CREATE TRIGGER fail_gate_decision_event
BEFORE INSERT ON runflow_events
WHEN NEW.type = 'human_approved'
BEGIN
  SELECT RAISE(ABORT, 'injected gate decision failure');
END`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	if _, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "approve", "", ""); err == nil || !strings.Contains(err.Error(), "injected gate decision failure") {
		t.Fatalf("approve err = %v, want injected transaction failure", err)
	}
	gate, err = store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil || gate.Status != RunflowNodePending {
		t.Fatalf("gate after rollback = %#v err=%v, want waiting_user", gate, err)
	}
	events, err := NewRouterStore(store.db).ListEventsByTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("router events after rollback = %+v, want none", events)
	}
}

// HumanGate 在任务对话里是一份等待用户决定的统一审批待办：必须带 prompt/node
// 身份，并在 approve/reject 后按同一决定收口。活动流已退役，新运行不再产生
// 等待卡与决定行。
func TestWorkflowHumanGatePendingAskTracksDecision(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-gate-card-task", "wf-gate-card-run", humanGateGraph())
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	pending := NewPendingAskStore(store.db)
	asks, err := pending.ListPendingAsks(ctx, PendingAskFilter{
		Source: PendingAskSourceWorkflowGate, Kind: PendingAskKindApproval, TaskID: run.TaskID,
	})
	if err != nil {
		t.Fatalf("ListPendingAsks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("gate asks = %d, want exactly 1", len(asks))
	}
	gate := asks[0]
	if gate.Status != PendingAskStatusPending || gate.RootID != root.ID || gate.NodeID != "gate" {
		t.Fatalf("gate ask = %#v, want pending in root %q on node gate", gate, root.ID)
	}
	payload := gate.ActionPayload
	if got, _ := payload["prompt"].(string); got != "确认可以上线" {
		t.Fatalf("gate payload prompt = %q, want 确认可以上线", got)
	}
	if got, _ := payload["node_id"].(string); got != "gate" {
		t.Fatalf("gate payload node_id = %q, want gate", got)
	}

	if _, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "approve", "", ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	settled, err := pending.GetPendingAsk(ctx, gate.ID)
	if err != nil {
		t.Fatalf("gate ask after approve: %v", err)
	}
	if settled.Status == PendingAskStatusPending || settled.Status == PendingAskStatusAnswering {
		t.Fatalf("gate ask status after approve = %q, want a settled terminal state", settled.Status)
	}
	node, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil {
		t.Fatalf("gate node: %v", err)
	}
	if node.Status != RunflowNodeSuccess {
		t.Fatalf("gate node status = %q, want success", node.Status)
	}
	activities, err := NewActivityStore(store.db).List(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("list activities: %v", err)
	}
	// gate 本身零活动行：不再有等待卡（type=human_gate）也不再有决定行（id 含 :human）。
	for _, item := range activities {
		if item.Type == ActivityTypeHumanGate || strings.Contains(item.ID, ":human") {
			t.Fatalf("gate still writes activity rows: %s type=%s id=%s", item.Body, item.Type, item.ID)
		}
	}
}

func TestWorkflowHumanGateRejectCancelsAndBlocksComments(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-gate-reject-task", "wf-gate-reject-run", humanGateGraph())
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	postTestComment(t, store, run.TaskID, "c1", "先别上线", "")

	rejected, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "reject", "c1", "")
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if rejected.Status != RunflowNodeCancelled {
		t.Fatalf("rejected gate status = %q, want cancelled", rejected.Status)
	}
	task, _ := store.GetTask(ctx, run.TaskID)
	if task.Status != StatusCancelled {
		t.Fatalf("task after reject = %q, want cancelled", task.Status)
	}
	if _, err := store.RunflowNodeByKey(ctx, run.ID, "done", "", 0); err == nil {
		t.Fatal("downstream node must not run after reject")
	}
	requests, err := store.ListContinueRequests(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(requests) != 1 || requests[0].Status != ContinueRequestBlocked {
		t.Fatalf("comments after reject = %#v, want blocked", requests)
	}
	dup, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "reject", "c1", "")
	if err != nil || dup.Status != RunflowNodeCancelled {
		t.Fatalf("duplicate reject = %#v err=%v, want idempotent cancelled", dup, err)
	}
}

func TestWorkflowHumanGateInvalidDecisionKeepsWaiting(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-gate-bad-task", "wf-gate-bad-run", humanGateGraph())
	if err := svc.AdvanceRunflow(ctx, store, run.TaskID); err != nil {
		t.Fatalf("AdvanceRunflow: %v", err)
	}
	_, err := svc.ResolveWorkflowHumanGate(ctx, root.ID, run.TaskID, "gate", "maybe", "", "")
	if err == nil || !strings.Contains(err.Error(), "invalid human gate decision") {
		t.Fatalf("invalid decision err = %v, want explicit invalid error", err)
	}
	gate, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
	if err != nil || gate.Status != RunflowNodePending {
		t.Fatalf("gate after invalid decision = %#v err=%v, want still waiting_user", gate, err)
	}
}
