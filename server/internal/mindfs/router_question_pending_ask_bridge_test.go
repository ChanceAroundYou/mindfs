package mindfs

import (
	"context"
	"testing"
)

// Router 提问的真值就是 PendingAsk 本身：它进用户待办清单，作答走统一的
// AnswerQuestionCard 入口并收成 delivered，答案同时落成下一条用户留言。
func TestRouterQuestionProjectsToPendingAskAndUserAnswerDelivers(t *testing.T) {
	ctx := context.Background()
	h := newAskHarness(t)
	store := NewPendingAskStore(h.f.store.db)
	ask, err := store.GetPendingAsk(ctx, h.ask.ID)
	if err != nil {
		t.Fatalf("router ask must be readable from pending_asks: %v", err)
	}
	if ask.Source != PendingAskSourceRouter || ask.Kind != PendingAskKindQuestion || ask.Status != PendingAskStatusPending {
		t.Fatalf("ask = %+v", ask)
	}
	lifecycle := NewPendingAskApprovalLifecycle(h.f.svc, func() string { return "user-bridge" })
	byTask, err := lifecycle.UserTaskPendingAsks(ctx, h.f.rootID, "user-bridge")
	if err != nil {
		t.Fatalf("UserTaskPendingAsks: %v", err)
	}
	if len(byTask[h.task.ID]) != 1 || byTask[h.task.ID][0].ID != ask.ID {
		t.Fatalf("user todo pending asks = %+v, want router ask %s", byTask[h.task.ID], ask.ID)
	}
	if _, _, err := h.f.activity.AnswerQuestionCardWithSource(ctx, h.task.ID, ask.ID,
		map[string]string{"q_0": "A"}, QuestionAnswerSourceUser); err != nil {
		t.Fatalf("answer router ask: %v", err)
	}
	delivered, err := store.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered {
		t.Fatalf("pending ask status = %q, want delivered", delivered.Status)
	}
	if len(delivered.Answer.Values) == 0 {
		t.Fatalf("answer values missing: %+v", delivered.Answer)
	}
}
