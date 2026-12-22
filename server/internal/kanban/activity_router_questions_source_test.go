package kanban

import (
	"context"
	"testing"
)

// Ask 作答来源审计：所有明确回答必须走 AnswerQuestionCard 这一条入口并记录
// 作答来源（user/controller）；新运行时的真值是 PendingAsk，来源落在待办的
// answer_claimed_by 上，待办收成 delivered。Router 不得回答自己的提问。
func TestAnswerQuestionCardRecordsAnsweredBy(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   PendingAskActorRole
	}{
		{QuestionAnswerSourceUser, PendingAskActorUser},
		{QuestionAnswerSourceController, PendingAskActorController},
	} {
		ctx := context.Background()
		h := newAskHarness(t)
		if _, _, err := h.f.activity.AnswerQuestionCardWithSource(ctx, "task-1", h.ask.ID,
			map[string]string{"q_0": "A"}, tc.source); err != nil {
			t.Fatalf("AnswerQuestionCardWithSource(%s): %v", tc.source, err)
		}
		ask, err := NewPendingAskStore(h.f.store.db).GetPendingAsk(ctx, h.ask.ID)
		if err != nil {
			t.Fatalf("GetPendingAsk: %v", err)
		}
		if ask.Status != PendingAskStatusDelivered {
			t.Fatalf("source=%s ask status = %q, want delivered", tc.source, ask.Status)
		}
		if ask.AnswerClaimedBy != tc.want {
			t.Fatalf("source=%s claimed_by = %q, want %q", tc.source, ask.AnswerClaimedBy, tc.want)
		}
	}
}

func TestAnswerQuestionCardDefaultsToUserAndRejectsUnknownSource(t *testing.T) {
	ctx := context.Background()
	h := newAskHarness(t)
	if _, _, err := h.f.activity.AnswerQuestionCard(ctx, "task-1", h.ask.ID,
		map[string]string{"q_0": "A"}); err != nil {
		t.Fatalf("AnswerQuestionCard default: %v", err)
	}
	ask, err := NewPendingAskStore(h.f.store.db).GetPendingAsk(ctx, h.ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if ask.AnswerClaimedBy != PendingAskActorUser || ask.Status != PendingAskStatusDelivered {
		t.Fatalf("default answer = claimed_by %q status %q, want user/delivered", ask.AnswerClaimedBy, ask.Status)
	}

	h2 := newAskHarness(t)
	if _, _, err := h2.f.activity.AnswerQuestionCardWithSource(ctx, "task-1", h2.ask.ID,
		map[string]string{"q_0": "A"}, "ghost"); err == nil {
		t.Fatal("unknown source must be rejected")
	}
	still, err := NewPendingAskStore(h2.f.store.db).GetPendingAsk(ctx, h2.ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if still.Status != PendingAskStatusPending {
		t.Fatalf("rejected answer must not close the ask, got %q", still.Status)
	}
}
