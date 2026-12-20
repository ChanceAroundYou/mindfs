package api

import (
	"context"
	"errors"
	"testing"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// S12 验收（docs/plans/2026-12-19-router-led-lifecycle.md §19.3）：
// C06 用户在节点 Session 内直接回答、C15 普通会话 ask_user 原有交互不受
// 统一机制影响。这两条钉在 AppContext 的统一回答入口（WS/HTTP 共用的
// PendingAskQuestionCoordinator 实现）上。

func s12SessionAskQuestions() []kanban.PendingAskQuestion {
	return []kanban.PendingAskQuestion{{
		ID:       "q_0",
		Question: "选哪个？",
		Options: []kanban.PendingAskOption{
			{ID: "o_0", Label: "A"},
			{ID: "o_1", Label: "B"},
		},
	}}
}

func s12NewAskStore(t *testing.T, app *AppContext, rootID string) (*kanban.TaskStore, *kanban.PendingAskStore) {
	t.Helper()
	root, err := app.GetRoot(rootID)
	if err != nil {
		t.Fatalf("get root: %v", err)
	}
	store, err := kanban.NewTaskStore(root)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	app.Kanban = kanban.NewService(app)
	asks, err := app.Kanban.PendingAskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("pending ask store: %v", err)
	}
	return store, asks
}

// C06：会话绑定的回答走会话路径 —— CAS 领取、释放回待答、确认只认
// ask 自己绑定的 session_key + tool_call_id。
func TestSessionBoundAnswerIsHandledThroughSessionPath(t *testing.T) {
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	store, asks := s12NewAskStore(t, app, rootID)
	if _, err := store.CreateTask(ctx,
		kanban.Task{ID: "task-c06", RootID: rootID, TaskNumber: 1, Name: "会话回答", Status: kanban.StatusPending},
		kanban.TaskEvent{ID: "ev-c06", TaskID: "task-c06", Type: "created"},
	); err != nil {
		t.Fatalf("create task: %v", err)
	}

	ask, err := asks.CreatePendingAsk(ctx, kanban.PendingAskCreate{
		ID: "ask-c06", TaskID: "task-c06",
		Source: kanban.PendingAskSourceSession, Kind: kanban.PendingAskKindQuestion,
		SessionKey: "sess-c06", ToolCallID: "call-c06", RootID: rootID,
		Questions: s12SessionAskQuestions(),
	})
	if err != nil {
		t.Fatalf("create ask: %v", err)
	}

	// 会话侧回答入口先经统一表做 CAS 领取。
	claim, err := app.ClaimSessionQuestionAnswer(ctx, rootID, "sess-c06", "call-c06",
		map[string]string{"q_0": "B"}, "user")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if !claim.Managed || claim.AskID != ask.ID || claim.ClaimToken == "" {
		t.Fatalf("claim = %#v, want managed claim on %s", claim, ask.ID)
	}

	// 同一题不能被第二个回答者抢走。
	if _, err := app.ClaimSessionQuestionAnswer(ctx, rootID, "sess-c06", "call-c06",
		map[string]string{"q_0": "A"}, "user"); !errors.Is(err, kanban.ErrPendingAskAlreadyClaimed) {
		t.Fatalf("second claim err = %v, want ErrPendingAskAlreadyClaimed", err)
	}

	// 投递确认只认 ask 绑定的会话与工具调用：换会话确认必须被拒。
	if err := app.AcknowledgeSessionQuestionAnswer(ctx, rootID, claim, "sess-other", "call-c06"); !errors.Is(err, kanban.ErrPendingAskTargetMismatch) {
		t.Fatalf("cross-session ack err = %v, want ErrPendingAskTargetMismatch", err)
	}

	// 投递失败释放回待答，允许重答。
	app.ReleaseSessionQuestionAnswer(ctx, rootID, claim)
	released, err := asks.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("get ask: %v", err)
	}
	if released.Status != kanban.PendingAskStatusPending || released.AnswerClaimToken != "" {
		t.Fatalf("released ask = %#v, want pending with no claim", released)
	}

	// 重答后在正确会话路径上确认 → delivered。
	reclaim, err := app.ClaimSessionQuestionAnswer(ctx, rootID, "sess-c06", "call-c06",
		map[string]string{"q_0": "B"}, "user")
	if err != nil {
		t.Fatalf("re-claim: %v", err)
	}
	if !reclaim.Managed || reclaim.AskID != ask.ID {
		t.Fatalf("re-claim = %#v", reclaim)
	}
	if err := app.AcknowledgeSessionQuestionAnswer(ctx, rootID, reclaim, "sess-c06", "call-c06"); err != nil {
		t.Fatalf("ack: %v", err)
	}
	delivered, err := asks.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("get ask: %v", err)
	}
	if delivered.Status != kanban.PendingAskStatusDelivered {
		t.Fatalf("status = %s, want delivered", delivered.Status)
	}
}

// C15：普通聊天会话没有登记 PendingAsk 时，统一机制不拦截（Managed=false，
// 旧路径照常）；任务外登记的会话提问仍能完整走完领取 → 确认回路。
func TestPlainChatSessionAskAnswerRoundTripUnaffected(t *testing.T) {
	ctx := context.Background()
	app, rootID := newWorkflowAdapterTestApp(t)
	s12NewAskStore(t, app, rootID)

	created, err := (&usecase.Service{Registry: app}).CreateSession(ctx, usecase.CreateSessionInput{
		RootID: rootID,
		Input: session.CreateInput{
			Type: session.TypeChat, Agent: "claude", Name: "普通会话",
		},
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// 未登记的会话问题：统一机制放行，沿用旧回答路径。
	claim, err := app.ClaimSessionQuestionAnswer(ctx, rootID, created.Key, "call-plain",
		map[string]string{"q_0": "继续"}, "user")
	if err != nil {
		t.Fatalf("claim plain: %v", err)
	}
	if claim.Managed {
		t.Fatal("plain chat session must not be intercepted by unified pending asks")
	}
	if err := app.AcknowledgeSessionQuestionAnswer(ctx, rootID, claim, created.Key, "call-plain"); err != nil {
		t.Fatalf("ack unmanaged claim: %v", err)
	}

	// 任务外登记的会话提问（普通会话里的 ask_user 落到统一表时）仍可完整回路。
	asks, err := app.Kanban.PendingAskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("pending ask store: %v", err)
	}
	plainAsk, err := asks.CreatePendingAsk(ctx, kanban.PendingAskCreate{
		ID:     "ask-c15-plain",
		Source: kanban.PendingAskSourceSession, Kind: kanban.PendingAskKindQuestion,
		SessionKey: created.Key, ToolCallID: "call-plain-2", RootID: rootID,
		Questions: []kanban.PendingAskQuestion{{ID: "q_0", Question: "确认？", AllowFreeText: true}},
	})
	if err != nil {
		t.Fatalf("create plain ask: %v", err)
	}
	plainClaim, err := app.ClaimSessionQuestionAnswer(ctx, rootID, created.Key, "call-plain-2",
		map[string]string{"q_0": "好"}, "user")
	if err != nil {
		t.Fatalf("claim plain ask: %v", err)
	}
	if !plainClaim.Managed || plainClaim.AskID != plainAsk.ID {
		t.Fatalf("plain claim = %#v, want managed claim on %s", plainClaim, plainAsk.ID)
	}
	if err := app.AcknowledgeSessionQuestionAnswer(ctx, rootID, plainClaim, created.Key, "call-plain-2"); err != nil {
		t.Fatalf("ack plain ask: %v", err)
	}
	delivered, err := asks.GetPendingAsk(ctx, plainAsk.ID)
	if err != nil {
		t.Fatalf("get plain ask: %v", err)
	}
	if delivered.Status != kanban.PendingAskStatusDelivered {
		t.Fatalf("status = %s, want delivered", delivered.Status)
	}
}
