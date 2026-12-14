package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// G-ZK 批次 3：Ask 作答来源审计。所有明确回答必须走 AnswerQuestionCard
// 这一条入口并记录 answered_by（user/controller/router），卡关闭、答案
// 落成绑定留言；普通聊天文本不许假装销卡——关闭只能经本入口。

func TestAnswerQuestionCardRecordsAnsweredBy(t *testing.T) {
	for _, source := range []string{QuestionAnswerSourceUser, QuestionAnswerSourceController, QuestionAnswerSourceRouter} {
		ctx := context.Background()
		h := newAskHarness(t)
		if _, _, err := h.f.activity.AnswerQuestionCardWithSource(ctx, "task-1", h.question.ID,
			map[string]string{"q_0": "A"}, source); err != nil {
			t.Fatalf("AnswerQuestionCardWithSource(%s): %v", source, err)
		}
		card := reloadTestActivity(t, h.f.store, h.question.ID)
		if card.Status != ActivityStatusCompleted {
			t.Fatalf("source=%s card status = %q, want completed", source, card.Status)
		}
		var payload struct {
			AnsweredBy string `json:"answered_by"`
		}
		if err := json.Unmarshal([]byte(card.PayloadJSON), &payload); err != nil {
			t.Fatalf("payload: %v", err)
		}
		if payload.AnsweredBy != source {
			t.Fatalf("source=%s answered_by = %q", source, payload.AnsweredBy)
		}
	}
}

func TestAnswerQuestionCardDefaultsToUserAndRejectsUnknownSource(t *testing.T) {
	ctx := context.Background()
	h := newAskHarness(t)
	if _, _, err := h.f.activity.AnswerQuestionCard(ctx, "task-1", h.question.ID,
		map[string]string{"q_0": "A"}); err != nil {
		t.Fatalf("AnswerQuestionCard default: %v", err)
	}
	card := reloadTestActivity(t, h.f.store, h.question.ID)
	if !strings.Contains(card.PayloadJSON, `"answered_by":"user"`) {
		t.Fatalf("default answered_by missing: %s", card.PayloadJSON)
	}

	h2 := newAskHarness(t)
	if _, _, err := h2.f.activity.AnswerQuestionCardWithSource(ctx, "task-1", h2.question.ID,
		map[string]string{"q_0": "A"}, "ghost"); err == nil {
		t.Fatal("unknown source must be rejected")
	}
	still := reloadTestActivity(t, h2.f.store, h2.question.ID)
	if still.Status != ActivityStatusWaitingUser {
		t.Fatalf("rejected answer must not close the card, got %q", still.Status)
	}
}
