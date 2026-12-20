package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// recordAnswerAsk 处理统一 Ask 的回答工具分支：先校验 ask 仍开放且答案满足
// 问题定义，再把标准化后的现场答案记成 answer_ask 动作交给 apply 领取/投递。
func (e *routerToolEnv) recordAnswerAsk(ctx context.Context, askID string, rawAnswers json.RawMessage, body, reason string) (string, error) {
	if e == nil || e.store == nil {
		return "", errors.New("task store required")
	}
	ask, err := NewPendingAskStore(e.store.db).GetPendingAsk(ctx, askID)
	if err != nil {
		return "", fmt.Errorf("pending ask %q: %w", askID, err)
	}
	if ask.Source == PendingAskSourceRouter {
		return "", errors.New("router 只能由用户回答自己的 ask_user，不能代答")
	}
	if ask.Kind != PendingAskKindQuestion {
		return "", fmt.Errorf("ask %s is %s, not a question", ask.ID, ask.Kind)
	}
	if ask.Status == PendingAskStatusDelivered {
		encoded, _ := json.Marshal(map[string]any{"status": string(ask.Status), "ask_id": ask.ID})
		return string(encoded), nil
	}
	if ask.Status != PendingAskStatusPending && ask.Status != PendingAskStatusAnswering {
		return "", fmt.Errorf("ask %s 已关闭（%s），无法回答", ask.ID, ask.Status)
	}
	live, err := decodeAnswerAskLiveAnswers(rawAnswers)
	if err != nil {
		return "", err
	}
	if len(live) == 0 && body != "" && len(ask.Questions) == 1 {
		live = map[string]string{ask.Questions[0].ID: body}
	}
	if len(live) == 0 {
		return "", errors.New("answers required")
	}
	if _, err := PendingAskAnswerFromLiveAnswers(ask, live); err != nil {
		return "", err
	}
	summary := body
	if summary == "" {
		summary = summarizeAnswerAsk(live)
	}
	return e.record(RouterAction{
		Kind:    RouterActionAnswerWaiting,
		AskID:   ask.ID,
		Body:    truncateRouterText(summary, 500),
		Answers: live,
		Reason:  truncateRouterText(reason, 500),
	})
}

func decodeAnswerAskLiveAnswers(raw json.RawMessage) (map[string]string, error) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("answers must be an object: %w", err)
	}
	out := make(map[string]string, len(fields))
	for key, value := range fields {
		text, err := decodeAnswerAskValue(value)
		if err != nil {
			return nil, fmt.Errorf("answer %q: %w", key, err)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		out[strings.TrimSpace(key)] = text
	}
	return out, nil
}

func decodeAnswerAskValue(raw json.RawMessage) (string, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return strings.Join(list, ", "), nil
	}
	var structured struct {
		Selected []string `json:"selected"`
		FreeText string   `json:"free_text"`
	}
	if err := json.Unmarshal(raw, &structured); err == nil &&
		(len(structured.Selected) > 0 || strings.TrimSpace(structured.FreeText) != "") {
		parts := append([]string{}, structured.Selected...)
		if strings.TrimSpace(structured.FreeText) != "" {
			parts = append(parts, strings.TrimSpace(structured.FreeText))
		}
		return strings.Join(parts, ", "), nil
	}
	return "", errors.New("expected string, string array, or {selected, free_text}")
}

func summarizeAnswerAsk(live map[string]string) string {
	parts := make([]string, 0, len(live))
	for id, answer := range live {
		parts = append(parts, id+"="+answer)
	}
	return strings.Join(parts, "; ")
}
