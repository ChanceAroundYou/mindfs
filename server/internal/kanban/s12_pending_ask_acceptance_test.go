package kanban

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// S12 验收（docs/plans/2026-12-19-router-led-lifecycle.md §19.3）：
// C01 节点普通提问不打扰用户待办、C04 用户答 Router 卡只回 Router、
// C11 WS 断连重连后未处理项还原。这三条共用统一 pending_asks 生命周期，
// 本文件钉住它们的存储与投影行为。

const s12PendingAskFixedNow = "2026-12-19T12:00:00Z"

func s12FixedClock() time.Time {
	now, err := time.Parse(time.RFC3339, s12PendingAskFixedNow)
	if err != nil {
		panic(err)
	}
	return now
}

func s12AskQuestions() []PendingAskQuestion {
	return []PendingAskQuestion{{
		ID:       "q_0",
		Question: "怎么走？",
		Options: []PendingAskOption{
			{ID: "o_0", Label: "A"},
			{ID: "o_1", Label: "B"},
		},
	}}
}

func s12SelectedB() PendingAskAnswer {
	return PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
		"q_0": {Selected: []string{"o_1"}},
	}}
}

// C01：Node/source_node 提问只进 Router 的 brief 与 API，绝不投影进用户待办。
func TestUserTaskPendingAsksExcludesNodeSource(t *testing.T) {
	ctx := context.Background()
	store, _, _, root := newWorkflowCommentFixture(t, "task-c01", "run-c01", workflowCommentTestGraph)
	asks := NewPendingAskStore(store.db)

	if _, err := asks.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-c01-node", TaskID: "task-c01", NodeID: "build",
		Source: PendingAskSourceNode, Kind: PendingAskKindQuestion,
		SessionKey: "sess-node-c01", ToolCallID: "call-node-c01",
		UserID: "user-c01", RootID: root.ID,
		Questions: s12AskQuestions(),
	}); err != nil {
		t.Fatalf("create node ask: %v", err)
	}
	if _, err := asks.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-c01-router", TaskID: "task-c01",
		Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		SessionKey: "sess-router-c01", ToolCallID: "call-router-c01",
		UserID: "user-c01", RootID: root.ID,
		Questions: s12AskQuestions(),
	}); err != nil {
		t.Fatalf("create router ask: %v", err)
	}
	gate := pendingAskApprovalInput()
	gate.ID = "ask-c01-gate"
	gate.TaskID = "task-c01"
	gate.UserID = "user-c01"
	gate.RootID = root.ID
	if _, err := asks.CreatePendingAsk(ctx, gate); err != nil {
		t.Fatalf("create gate approval: %v", err)
	}

	lifecycle := &PendingAskApprovalLifecycle{
		resolveStore: func(string) (*PendingAskStore, error) { return asks, nil },
		now:          s12FixedClock,
	}
	byTask, err := lifecycle.UserTaskPendingAsks(ctx, root.ID, "user-c01")
	if err != nil {
		t.Fatalf("UserTaskPendingAsks: %v", err)
	}
	sources := map[string]PendingAskSource{}
	for _, item := range byTask["task-c01"] {
		sources[item.ID] = item.Source
	}
	if _, ok := sources["ask-c01-node"]; ok {
		t.Fatal("node source ask leaked into the user todo projection")
	}
	if sources["ask-c01-router"] != PendingAskSourceRouter {
		t.Fatalf("router ask missing from user todo: %#v", sources)
	}
	if _, ok := sources["ask-c01-gate"]; !ok {
		t.Fatalf("gate approval missing from user todo: %#v", sources)
	}

	// Router 侧看得到：brief 投影（attachPendingQuestion 用的就是这条查询）
	// 带 node 提问、滤掉 router 自己的提问。
	rs := &RouterService{}
	brief := &SituationBrief{Task: RouterBriefTask{ID: "task-c01"}}
	rs.attachPendingQuestion(ctx, store, brief)
	var sawNode bool
	for _, item := range brief.PendingAsks {
		switch item.AskID {
		case "ask-c01-node":
			sawNode = true
			if item.Source != string(PendingAskSourceNode) {
				t.Fatalf("brief ask source = %q, want node", item.Source)
			}
		case "ask-c01-router":
			t.Fatal("router's own ask must not appear in the router brief pending asks")
		}
	}
	if !sawNode {
		t.Fatal("router brief is missing the node ask")
	}
	// Router 自己的提问走 PendingQuestion 投影（真值已是 pending_asks，
	// ActivityID 就是待办主键），不再进 PendingAsks 清单。
	if brief.PendingQuestion == nil || brief.PendingQuestion.ActivityID != "ask-c01-router" {
		t.Fatalf("brief pending question = %+v, want the router ask projection", brief.PendingQuestion)
	}
	if brief.PendingQuestion.Question != "怎么走？" || len(brief.PendingQuestion.Options["q_0"]) != 2 {
		t.Fatalf("brief pending question = %+v, want the question with its options", brief.PendingQuestion)
	}

	// 统一 API 面同样能看到 node 提问（用户不被打扰 ≠ 数据不可见）。
	rows, err := asks.ListPendingAsks(ctx, PendingAskFilter{RootID: root.ID, Status: PendingAskStatusPending})
	if err != nil {
		t.Fatalf("ListPendingAsks: %v", err)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row.ID] = true
	}
	for _, id := range []string{"ask-c01-node", "ask-c01-router", "ask-c01-gate"} {
		if !seen[id] {
			t.Fatalf("ListPendingAsks missing %s", id)
		}
	}
}

// C04：Router 不能代答自己的 ask_user；答案只回 Router 自己的会话，
// 直投节点会话的投递确认必须被拒。
func TestAnsweringRouterCardDoesNotDeliverStraightToNode(t *testing.T) {
	ctx := context.Background()
	store, activity, decision, reply := answerDecisionFixture(t, "task-c04", "run-c04", "decision-c04")
	deliverer := &fakeQuestionDeliverer{}
	activity.SetNodeQuestionDeliverer(deliverer)

	asks := NewPendingAskStore(store.db)
	routerAsk, err := asks.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-c04-router", TaskID: "task-c04",
		Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		SessionKey: "sess-router-c04", ToolCallID: "call-router-c04",
		Questions: s12AskQuestions(),
	})
	if err != nil {
		t.Fatalf("create router ask: %v", err)
	}
	task, err := store.GetTask(ctx, "task-c04")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}

	action := RouterAction{
		Seq: 1, Kind: RouterActionAnswerWaiting,
		AskID: routerAsk.ID, Answers: map[string]string{"q_0": "B"},
	}
	err = activity.applyRouteAnswerAsk(ctx, decision, task, reply, &routeApplyState{}, action)
	if err == nil {
		t.Fatal("route apply accepted answering the router's own ask_user")
	}
	if !strings.Contains(err.Error(), "不能代答") {
		t.Fatalf("apply err = %v, want the router-source rejection", err)
	}
	if deliverer.calls != 0 {
		t.Fatal("router-source answer was delivered straight into a session")
	}
	untouched, err := asks.GetPendingAsk(ctx, routerAsk.ID)
	if err != nil {
		t.Fatalf("get ask: %v", err)
	}
	if untouched.Status != PendingAskStatusPending || untouched.AnswerClaimToken != "" {
		t.Fatalf("router ask state = %#v, want untouched pending", untouched)
	}

	// 只有用户能答 Router 自己的 ask。
	if _, err := asks.ClaimQuestionAnswer(ctx, routerAsk.ID, PendingAskAnswerClaim{
		Answers: s12SelectedB(), AnsweredBy: PendingAskActorRouter,
	}); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("router self-claim err = %v, want ErrPendingAskUnauthorized", err)
	}
	claimed, err := asks.ClaimQuestionAnswer(ctx, routerAsk.ID, PendingAskAnswerClaim{
		Answers: s12SelectedB(), AnsweredBy: PendingAskActorUser, ClaimToken: "tok-c04",
	})
	if err != nil {
		t.Fatalf("user claim: %v", err)
	}
	if claimed.Status != PendingAskStatusAnswering {
		t.Fatalf("claimed status = %s, want answering", claimed.Status)
	}

	// 投递确认只认 ask 自己绑定的会话：把答案确认到节点会话必须被拒。
	if _, err := asks.AcknowledgeAnswerDelivered(ctx, routerAsk.ID, PendingAskDeliveryAck{
		ClaimToken: "tok-c04", SessionKey: "sess-node-c04", ToolCallID: "call-router-c04",
	}); !errors.Is(err, ErrPendingAskTargetMismatch) {
		t.Fatalf("node-target ack err = %v, want ErrPendingAskTargetMismatch", err)
	}
	delivered, err := asks.AcknowledgeAnswerDelivered(ctx, routerAsk.ID, PendingAskDeliveryAck{
		ClaimToken: "tok-c04", SessionKey: "sess-router-c04", ToolCallID: "call-router-c04",
	})
	if err != nil {
		t.Fatalf("ack on router session: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered {
		t.Fatalf("status = %s, want delivered", delivered.Status)
	}
}

// C11：连接断开后重开库，未处理的待办必须还原且仍可完整走完回答回路。
func TestReconnectRestoresUnhandledPendingAsks(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "pending-asks-reconnect.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(pendingAsksDDL); err != nil {
		t.Fatalf("apply pendingAsksDDL: %v", err)
	}
	store := NewPendingAskStore(db)
	store.now = s12FixedClock

	if _, err := store.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-c11-router", TaskID: "task-c11",
		Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		SessionKey: "sess-router-c11", ToolCallID: "call-router-c11",
		UserID: "user-c11", RootID: "root-c11",
		Questions: s12AskQuestions(),
	}); err != nil {
		t.Fatalf("create router ask: %v", err)
	}
	if _, err := store.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-c11-node", TaskID: "task-c11", NodeID: "build",
		Source: PendingAskSourceNode, Kind: PendingAskKindQuestion,
		SessionKey: "sess-node-c11", ToolCallID: "call-node-c11",
		UserID: "user-c11", RootID: "root-c11",
		Questions: s12AskQuestions(),
	}); err != nil {
		t.Fatalf("create node ask: %v", err)
	}
	gate := pendingAskApprovalInput()
	gate.ID = "ask-c11-gate"
	gate.TaskID = "task-c11"
	gate.UserID = "user-c11"
	gate.RootID = "root-c11"
	if _, err := store.CreatePendingAsk(ctx, gate); err != nil {
		t.Fatalf("create gate approval: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store db: %v", err)
	}

	// 重连：新连接、新 store 实例读同一个库。
	reopenedDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("reopen sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = reopenedDB.Close() })
	if _, err := reopenedDB.Exec(pendingAsksDDL); err != nil {
		t.Fatalf("reapply pendingAsksDDL: %v", err)
	}
	reopened := NewPendingAskStore(reopenedDB)
	reopened.now = s12FixedClock

	// 工具调用身份仍能解析节点提问（Router 可继续代答）。
	got, err := reopened.GetPendingAskByToolCall(ctx, "sess-node-c11", "call-node-c11")
	if err != nil {
		t.Fatalf("GetPendingAskByToolCall after reconnect: %v", err)
	}
	if got.ID != "ask-c11-node" || got.Status != PendingAskStatusPending {
		t.Fatalf("node ask after reconnect = %#v, want pending", got)
	}

	// 用户待办还原：Router 提问与关卡审批回来；Node 提问仍不进用户待办。
	lifecycle := &PendingAskApprovalLifecycle{
		resolveStore: func(string) (*PendingAskStore, error) { return reopened, nil },
		now:          s12FixedClock,
	}
	byTask, err := lifecycle.UserTaskPendingAsks(ctx, "root-c11", "user-c11")
	if err != nil {
		t.Fatalf("UserTaskPendingAsks after reconnect: %v", err)
	}
	sources := map[string]PendingAskSource{}
	for _, item := range byTask["task-c11"] {
		sources[item.ID] = item.Source
	}
	if _, ok := sources["ask-c11-node"]; ok {
		t.Fatal("node ask leaked into the user todo after reconnect")
	}
	if sources["ask-c11-router"] != PendingAskSourceRouter {
		t.Fatalf("router ask missing after reconnect: %#v", sources)
	}
	if _, ok := sources["ask-c11-gate"]; !ok {
		t.Fatalf("gate approval missing after reconnect: %#v", sources)
	}

	// 重连后回答回路仍可完整走完。
	claimed, err := reopened.ClaimQuestionAnswer(ctx, "ask-c11-router", PendingAskAnswerClaim{
		Answers: s12SelectedB(), AnsweredBy: PendingAskActorUser, ClaimToken: "tok-c11",
	})
	if err != nil {
		t.Fatalf("claim after reconnect: %v", err)
	}
	if claimed.Status != PendingAskStatusAnswering {
		t.Fatalf("claimed status = %s, want answering", claimed.Status)
	}
	delivered, err := reopened.AcknowledgeAnswerDelivered(ctx, "ask-c11-router", PendingAskDeliveryAck{
		ClaimToken: "tok-c11", SessionKey: "sess-router-c11", ToolCallID: "call-router-c11",
	})
	if err != nil {
		t.Fatalf("ack after reconnect: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered {
		t.Fatalf("status = %s, want delivered", delivered.Status)
	}
}
