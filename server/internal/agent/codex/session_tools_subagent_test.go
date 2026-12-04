package codex

import (
	"encoding/json"
	"testing"

	codextypes "github.com/fanwenlin/codex-go-sdk/types"
)

// subAgentActivity 是 codex 0.172 直播流里唯一的子代理信号。这条映射一旦丢失，
// 子会话不会创建、子线程不会订阅 —— 列表里就只剩旧导入行（实测事故）。
func TestMapUnknownToolItemSubAgentActivity(t *testing.T) {
	tests := []struct {
		name       string
		kind       string
		started    bool
		wantStatus string
	}{
		{name: "started", kind: "started", started: true, wantStatus: "running"},
		{name: "interacted", kind: "interacted", started: false, wantStatus: "running"},
		{name: "completed", kind: "completed", started: false, wantStatus: "complete"},
		{name: "interrupted", kind: "interrupted", started: false, wantStatus: "failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"id":              "item-1",
				"type":            "subAgentActivity",
				"agentPath":       "/root/fit_gate_resume",
				"agentThreadId":   "01a23eb3-01f5-77d0-afad-1af141fd7c13",
				"kind":            tc.kind,
				"model":           "gpt-6.2-sol",
				"reasoningEffort": "high",
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			item := &codextypes.UnknownItem{Type: "subAgentActivity", Raw: raw}
			toolCall, ok := mapUnknownToolItem(item, tc.started)
			if !ok {
				t.Fatalf("mapUnknownToolItem 未识别 subAgentActivity")
			}
			if toolCall.CallID != "01a23eb3-01f5-77d0-afad-1af141fd7c13" {
				t.Fatalf("CallID = %q，应以 agentThreadId 去重活动记录", toolCall.CallID)
			}
			if toolCall.Status != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", toolCall.Status, tc.wantStatus)
			}
			if toolCall.RawType != "subAgentActivity" {
				t.Fatalf("RawType = %q, want subAgentActivity", toolCall.RawType)
			}
			if got := stringMetaForTest(toolCall.Meta, "rawType"); got != "collabToolCall" {
				t.Fatalf("meta.rawType = %q，前端按它渲染 collab 卡片", got)
			}
			if got := stringMetaForTest(toolCall.Meta, "prompt"); got != "fit_gate_resume" {
				t.Fatalf("meta.prompt = %q，应取 agentPath 末段作子会话名", got)
			}
			if got := stringMetaForTest(toolCall.Meta, "agentThreadId"); got != "01a23eb3-01f5-77d0-afad-1af141fd7c13" {
				t.Fatalf("meta.agentThreadId = %q", got)
			}
			if got := stringMetaForTest(toolCall.Meta, "model"); got != "gpt-6.2-sol" {
				t.Fatalf("meta.model = %q", got)
			}
		})
	}
}

func TestMapUnknownToolItemSubAgentActivityRequiresThreadID(t *testing.T) {
	raw := json.RawMessage(`{"id":"item-1","type":"subAgentActivity","agentPath":"/root/x","kind":"started"}`)
	if _, ok := mapUnknownToolItem(&codextypes.UnknownItem{Type: "subAgentActivity", Raw: raw}, true); ok {
		t.Fatalf("没有 agentThreadId 时不应映射出工具卡")
	}
}

func stringMetaForTest(meta map[string]any, key string) string {
	value, _ := meta[key].(string)
	return value
}
