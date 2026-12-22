package kanban

// S5 会话连续性的失败面（B06–B10）。
//
// 已有的用例覆盖了绑定解析（workflow_session_binding_test.go）、首次绑定策略与
// 已解绑行的纯函数判定（workflow_node_session_bind_test.go）、会话模式取值
// （router_session_mode_test.go）与 FinishRunflowNode 的过期回写拒绝。这里补
// 的是服务层还没被钉住的部分：
//
//   B06 Node 失败后重试 → 当前 Session 不变
//   B08 指定不存在/不属于该节点的 Session → 明确拒绝，不新建也不静默回落
//   B09 已解绑节点恢复 → 不重新执行首次会话策略
//   B10 切换 Session 后旧执行结果到达 → 拒绝过期回写（Router 事件账本一侧）

import (
	"context"
	"strings"
	"testing"
)

// s5Harness 建任务 + Run，并把给定节点行直接落库。节点行绕开 driver 写入，
// 会话断言因此不依赖异步执行的结果。
func s5Harness(t *testing.T, runID string, runflowNodes ...RunflowNode) (*Service, *TaskStore, Task, *Runflow) {
	t.Helper()
	svc, _, store, task, run := newRuntimeHarness(t, agentGraph("build", "review", "lint"), runID)
	if run.ID != runID {
		t.Fatalf("run id = %q, want %q", run.ID, runID)
	}
	svc.SetWorkflowNodeRunner(&sharedSessionFakeRunner{})
	ctx := context.Background()
	for _, nr := range runflowNodes {
		nr.RunID = run.ID
		must(t, store.UpsertRunflowNode(ctx, nr), "UpsertRunflowNode(%s)", nr.ID)
	}
	return svc, store, task, run
}

// s5RunflowNodesOf 数某个节点已经落了几行 attempt：被拒绝的动作不能留下 attempt+1。
func s5RunflowNodesOf(t *testing.T, store *TaskStore, runID, nodeID string) int {
	t.Helper()
	rows, err := store.ListRunflowNodes(context.Background(), runID)
	must(t, err, "ListRunflowNodes(%s)", runID)
	count := 0
	for _, row := range rows {
		if row.NodeID == nodeID {
			count++
		}
	}
	return count
}

// B08：Router 点名了一个会话，而这个会话不属于该节点。四种「说不通」的会话请求
// 都必须明确拒绝 —— 回落到旧会话或另开一条都会让答复进错会话。
func TestRetryRejectsSessionTheNodeNeverHeld(t *testing.T) {
	ctx := context.Background()
	svc, store, task, run := s5Harness(t, "run-s5-reject",
		RunflowNode{ID: "nr-build", NodeID: "build", Status: RunflowNodeFail,
			SessionKey: "sess-build", ExecutionGen: 1, BindingVersion: 1},
		RunflowNode{ID: "nr-review", NodeID: "review", Status: RunflowNodeFail,
			SessionKey: "sess-review", ExecutionGen: 1, BindingVersion: 1},
		RunflowNode{ID: "nr-lint", NodeID: "lint", Status: RunflowNodeFail,
			SessionKey: "", ExecutionGen: 1, BindingVersion: 1})

	cases := []struct {
		name          string
		runflowNodeID string
		sessionMode   string
		sessionKey    string
		wantInErr     string
	}{
		{
			name:          "sibling node session",
			runflowNodeID: "nr-build",
			sessionMode:   RouterSessionModeContinue,
			sessionKey:    "sess-review",
			wantInErr:     "not a session of node",
		},
		{
			name:          "session that never existed",
			runflowNodeID: "nr-build",
			sessionMode:   RouterSessionModeContinue,
			sessionKey:    "sess-never-created",
			wantInErr:     "not a session of node",
		},
		{
			name:          "session paired with session_mode=new",
			runflowNodeID: "nr-build",
			sessionMode:   RouterSessionModeNew,
			sessionKey:    "sess-build",
			wantInErr:     "requires session_mode=continue",
		},
		{
			name:          "continue with no session to continue",
			runflowNodeID: "nr-lint",
			sessionMode:   RouterSessionModeContinue,
			sessionKey:    "",
			wantInErr:     "has no session to continue",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := s5RunflowNodesOf(t, store, run.ID, nodeIDOf(tc.runflowNodeID))
			_, err := svc.RetryFailedWorkflowNodeWithSession(ctx, task.RootID, task.ID,
				tc.runflowNodeID, "接着上一轮做", tc.sessionMode, tc.sessionKey)
			if err == nil {
				t.Fatalf("retry accepted %q on %s", tc.sessionKey, tc.runflowNodeID)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("err = %v, want it to say %q", err, tc.wantInErr)
			}
			if after := s5RunflowNodesOf(t, store, run.ID, nodeIDOf(tc.runflowNodeID)); after != before {
				t.Fatalf("rejected retry still created an attempt: %d -> %d", before, after)
			}
		})
	}
}

func nodeIDOf(runflowNodeID string) string {
	switch runflowNodeID {
	case "nr-build":
		return "build"
	case "nr-review":
		return "review"
	default:
		return "lint"
	}
}

// B08（答复侧）：答复只能回到发起提问的那个节点的会话。
func TestAnswerWaitingNodeRejectsForeignSession(t *testing.T) {
	ctx := context.Background()
	svc, store, task, run := s5Harness(t, "run-s5-answer",
		RunflowNode{ID: "nr-build", NodeID: "build", Status: RunflowNodePending,
			PendingReason: RunflowNodePendingReasonAwaitingAnswer,
			SessionKey:    "sess-build", ExecutionGen: 1, BindingVersion: 1},
		RunflowNode{ID: "nr-review", NodeID: "review", Status: RunflowNodePending,
			PendingReason: RunflowNodePendingReasonAwaitingAnswer,
			SessionKey:    "sess-review", ExecutionGen: 1, BindingVersion: 1})

	_, _, err := svc.AnswerWaitingWorkflowNodeWithSession(ctx, task.RootID, task.ID,
		"nr-build", "选 A", "", RouterSessionModeContinue, "sess-review")
	if err == nil {
		t.Fatal("answer was routed into another node's session")
	}
	if !strings.Contains(err.Error(), "not a session of node") {
		t.Fatalf("err = %v, want an explicit session refusal", err)
	}
	if rows := s5RunflowNodesOf(t, store, run.ID, "build"); rows != 1 {
		t.Fatalf("build attempts = %d, want 1 (the rejection must not create one)", rows)
	}
}

// B06：失败节点重试不换会话。默认重试与显式 continue 都必须留在原会话上，
// 否则用户在原会话里看到的上下文会被下一次尝试悄悄丢掉。
//
// 两条重试分别落在不同节点上：重试会异步唤醒 driver，同一行上连着做两次会和
// driver 抢同一行的状态。
func TestRetryAfterFailureKeepsTheNodeSession(t *testing.T) {
	ctx := context.Background()
	svc, _, task, _ := s5Harness(t, "run-s5-retry",
		RunflowNode{ID: "nr-build", NodeID: "build", Status: RunflowNodeFail,
			SessionKey: "sess-build", ExecutionGen: 1, BindingVersion: 1},
		RunflowNode{ID: "nr-review", NodeID: "review", Status: RunflowNodeFail,
			SessionKey: "sess-review", ExecutionGen: 1, BindingVersion: 1})

	retried, err := svc.RetryFailedWorkflowNode(ctx, task.RootID, task.ID, "nr-build", "重试")
	must(t, err, "RetryFailedWorkflowNode")
	if retried.SessionKey != "sess-build" {
		t.Fatalf("retried session = %q, want sess-build", retried.SessionKey)
	}
	// 重试复活同一行：身份不变，只有 execution_gen 前移。
	if retried.ID != "nr-build" || retried.ExecutionGen != 2 {
		t.Fatalf("retry identity = %s/gen %d, want nr-build/gen 2", retried.ID, retried.ExecutionGen)
	}
	if retried.BindingVersion != 1 {
		t.Fatalf("retry moved the binding version to %d, want it untouched", retried.BindingVersion)
	}

	// 显式点名同一条会话也必须落在同一条上，而不是另开。
	again, err := svc.RetryFailedWorkflowNodeWithSession(ctx, task.RootID, task.ID,
		"nr-review", "继续用这条会话", RouterSessionModeContinue, "sess-review")
	must(t, err, "RetryFailedWorkflowNodeWithSession")
	if again.SessionKey != "sess-review" {
		t.Fatalf("explicit continue session = %q, want sess-review", again.SessionKey)
	}
	if again.ID != "nr-review" || again.ExecutionGen != 2 {
		t.Fatalf("explicit retry identity = %s/gen %d, want nr-review/gen 2", again.ID, again.ExecutionGen)
	}

	waitRuntimeIdle(t, svc, task.RootID, task.ID)
}

// B09：节点被显式解绑后恢复，不重新执行首次会话策略。首次绑定的 session_id
// 只在真正首次执行时生效；解绑过的行不能把它复活，也不能被静默塞进 Run 会话。
func TestDetachedNodeResumeDoesNotReapplyInitialSessionPolicy(t *testing.T) {
	ctx := context.Background()
	runner := &sharedSessionFakeRunner{}
	svc := NewService(nil)
	svc.SetWriterGate(NewWriterGate())
	svc.SetWorkflowNodeRunner(runner)
	store, rootID := sessionBindingStore(t)
	task := seedSessionBindingTask(t, ctx, store, rootID)
	run := seedSessionBindingRun(t, ctx, store, task.ID)
	node := WorkflowNode{ID: "a", Name: "A", Kind: NodeKindAgent, Params: map[string]any{
		"prompt":          "do",
		"session_binding": map[string]any{"mode": "session_id", "session_id": "sess-initial"},
	}}

	if _, err := svc.StartWorkflowNode(ctx, store, run, node,
		RunflowNode{ID: "nr-first", RunID: run.ID, NodeID: "a"}); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if len(runner.execs) != 1 || runner.execs[0].BoundSessionKey != "sess-initial" {
		t.Fatalf("first exec bound = %+v, want sess-initial", runner.execs)
	}

	// 解绑后的行：binding_version > 0 且当前会话为空。恢复时既不能复活首次绑定，
	// 也不能被静默并进 Run 已经绑定的共享会话或悄悄开新会话；必须显式要求 new_session。
	detached := RunflowNode{ID: "nr-detached", RunID: run.ID, NodeID: "a", BindingVersion: 1}
	if _, err := svc.StartWorkflowNode(ctx, store, run, node, detached); err == nil {
		t.Fatal("resume after detach silently created a new session")
	}
	if len(runner.execs) != 1 {
		t.Fatalf("execs after refused detached resume = %d, want 1", len(runner.execs))
	}
	explicit := detached
	explicit.Input = map[string]any{workflowNodeSessionModeKey: RouterSessionModeNew}
	if _, err := svc.StartWorkflowNode(ctx, store, run, node, explicit); err != nil {
		t.Fatalf("explicit new_session after detach: %v", err)
	}
	if len(runner.execs) != 2 {
		t.Fatalf("execs = %d, want 2", len(runner.execs))
	}
	got := runner.execs[1]
	if got.BoundSessionKey != "" {
		t.Errorf("detached resume revived the initial binding %q", got.BoundSessionKey)
	}
	if got.SpecifiedSessionKey != "" {
		t.Errorf("detached resume inherited a specified session %q", got.SpecifiedSessionKey)
	}
}

// B10：节点换到新会话之后，旧会话那一轮的结算结果不得再进 Router 事件账本。
// 账本归属校验按 session_key + execution_gen + binding_version 三件一起判，
// 少任何一件都会让过期结果被当成当前进展。
func TestSettleSessionTurnRejectsResultFromSwitchedSession(t *testing.T) {
	ctx := context.Background()
	f := newTurnSettledFixture(t, "task-s5-stale", "sess-main")
	run := &Runflow{ID: "run-s5", TaskID: f.taskID, Revision: 1,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "build", Kind: NodeKindAgent}}}}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "CreateRunflowAndSetEngine")

	// 节点在 sess-old 上失败，binding_version=1。
	failed := RunflowNode{ID: "nr-s5", RunID: run.ID, NodeID: "build",
		Status: RunflowNodeFail, SessionKey: "sess-old", ExecutionGen: 1, BindingVersion: 1}
	must(t, f.store.UpsertRunflowNode(ctx, failed), "UpsertRunflowNode")
	owner := failed

	// 基线：绑定还指着 sess-old 时，这一轮照常入账。
	inserted, err := f.svc.SettleSessionTurn(ctx, f.rootID, TurnSettledInput{
		Owner: &owner, SessionKey: "sess-old", TurnID: "turn-current", Excerpt: "还在旧会话上",
	})
	must(t, err, "SettleSessionTurn (current binding)")
	if !inserted {
		t.Fatal("the current binding did not record its own turn")
	}

	// 换绑到 sess-new：binding_version 前移，旧会话不再是当前绑定。
	must(t, f.store.RebindWorkflowNodeSession(ctx, failed, "sess-new"), "RebindWorkflowNodeSession")

	stale, err := f.svc.SettleSessionTurn(ctx, f.rootID, TurnSettledInput{
		Owner: &owner, SessionKey: "sess-old", TurnID: "turn-stale", Excerpt: "旧会话迟到的结果",
	})
	must(t, err, "SettleSessionTurn (stale)")
	if stale {
		t.Fatal("a result from the switched-away session was recorded")
	}
	events := f.events(t, RouterEventTurnSettled)
	if len(events) != 1 {
		t.Fatalf("turn_settled events = %d, want only the one from the current binding", len(events))
	}
	for _, ev := range events {
		if got := routerEventPayloadString(ev.PayloadJSON, "turn_id"); got != "turn-current" {
			t.Fatalf("recorded turn_id = %q, want turn-current", got)
		}
	}
	if _, err := f.store.RunflowNodeByID(ctx, failed.ID); err != nil {
		t.Fatalf("node run lost: %v", err)
	}
}
