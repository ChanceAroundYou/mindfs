package usecase

import (
	"reflect"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

// codex 0.172 的 spawnAgent 不再以 collabAgentToolCall 下发，子代理只在
// subAgentActivity 上出现。确保两条来源都能给出 receiver thread id。
func TestSubagentReceiverThreadIDs(t *testing.T) {
	tests := []struct {
		name     string
		toolCall agenttypes.ToolCall
		want     []string
	}{
		{
			name: "collabToolCall 走 receiverThreadIds",
			toolCall: agenttypes.ToolCall{
				RawType: "collabToolCall",
				Meta:    map[string]any{"receiverThreadIds": []any{"thread-a", "thread-b"}},
			},
			want: []string{"thread-a", "thread-b"},
		},
		{
			name: "subAgentActivity 走 agentThreadId",
			toolCall: agenttypes.ToolCall{
				RawType: "subAgentActivity",
				Meta:    map[string]any{"agentThreadId": "01a23eb3-01f5-77d0-afad-1af141fd7c13"},
			},
			want: []string{"01a23eb3-01f5-77d0-afad-1af141fd7c13"},
		},
		{
			name: "subAgentActivity 缺 thread id 时不挂子会话",
			toolCall: agenttypes.ToolCall{
				RawType: "subAgentActivity",
				Meta:    map[string]any{"agentThreadId": "  "},
			},
			want: nil,
		},
		{
			name:     "其它 rawType 不参与",
			toolCall: agenttypes.ToolCall{RawType: "commandExecution"},
			want:     nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := subagentReceiverThreadIDs(tc.toolCall); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("subagentReceiverThreadIDs = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestSubagentToolCallFinished(t *testing.T) {
	for status, want := range map[string]bool{
		"running":     false,
		"":            false,
		"complete":    true,
		"completed":   true,
		"failed":      true,
		"interrupted": true,
		"Success":     true,
	} {
		if got := subagentToolCallFinished(agenttypes.ToolCall{Status: status}); got != want {
			t.Fatalf("subagentToolCallFinished(%q) = %v, want %v", status, got, want)
		}
	}
}
