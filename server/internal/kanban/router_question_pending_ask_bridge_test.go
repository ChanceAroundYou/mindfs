package kanban

import (
	"context"
	"testing"
)

func TestRouterQuestionProjectsToPendingAskAndUserAnswerDelivers(t *testing.T) {
	ctx := context.Background()
	h := newAskHarness(t)
	store := NewPendingAskStore(h.f.store.db)
	ask, err := store.GetPendingAsk(ctx, routerQuestionPendingAskID(h.question.ID))
	if err != nil {
		t.Fatalf("router question must project into pending_asks: %v", err)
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
	if _, _, err := h.f.activity.AnswerQuestionCardWithSource(ctx, h.task.ID, h.question.ID,
		map[string]string{"q_0": "A"}, QuestionAnswerSourceUser); err != nil {
		t.Fatalf("answer router card: %v", err)
	}
	delivered, err := store.GetPendingAsk(ctx, ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered {
		t.Fatalf("pending ask status = %q, want delivered", delivered.Status)
	}
}
