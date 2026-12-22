package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// answerTool 是统一 PendingAsk 的答复写入口：只认 ask_id，节点提问由合成
// PendingAsk 承载，不再按 node_id 在当轮解析目标或兼容旧答复字段。
func (e *routerToolEnv) answerTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_answer_ask",
		Object:      RouterToolNode,
		Action:      "answer_ask",
		Description: "回答一条待处理 Ask：给 ask_id，并在 answers 里按 q_0/q_1 填选项或文本。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"ask_id": map[string]any{"type": "string", "description": "待处理 Ask 的 ID（来自现场 pending_asks）"},
			"answers": map[string]any{
				"type":                 "object",
				"description":          "问题 ID → 答案：字符串、字符串数组，或 {selected, free_text}",
				"additionalProperties": map[string]any{},
			},
			"reason": map[string]any{"type": "string"},
		}, []string{"ask_id", "answers"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				AskID   string          `json:"ask_id"`
				Answers json.RawMessage `json:"answers"`
				Reason  string          `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			askID := strings.TrimSpace(args.AskID)
			if askID == "" {
				return "", errors.New("ask_id required; legacy waiting-node answers are retired")
			}
			return e.recordAnswerAsk(ctx, askID, args.Answers, args.Reason)
		},
	}
}
