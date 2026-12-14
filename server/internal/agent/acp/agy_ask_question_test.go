package acp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

// agyAskQuestionRawInput 是 agy 1.5.30 ask_question 的真实 rawInput 形状
// （实测 ACP 流）：options 是字符串数组，多选字段名 is_multi_select。
func agyAskQuestionRawInput() map[string]any {
	v := map[string]any{
		"questions": []any{
			map[string]any{
				"question":        "你希望使用 7331 还是 8080 端口？",
				"options":         []any{"(Recommended) 7331", "8080"},
				"is_multi_select": false,
			},
		},
	}
	return v
}

func TestConvertEventRetagsAntigravityAskQuestionToolCard(t *testing.T) {
	askCalls := 0
	event := convertEvent(SessionUpdate{
		Type:      UpdateTypeToolCall,
		SessionID: "session-1",
		Raw: acpsdk.SessionUpdate{
			ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "call-agy-ask-1",
				Title:      "Run ask_question",
				Kind:       acpsdk.ToolKindOther,
				Status:     acpsdk.ToolCallStatusInProgress,
				RawInput:   agyAskQuestionRawInput(),
			},
		},
	}, func(string, []elicitationQuestion) { askCalls++ })

	toolCall, ok := event.Data.(types.ToolCall)
	if !ok {
		t.Fatalf("event.Data = %T, want ToolCall", event.Data)
	}
	if toolCall.Kind != types.ToolKindAskUser {
		t.Fatalf("kind = %q, want %q", toolCall.Kind, types.ToolKindAskUser)
	}
	rawMeta, _ := json.Marshal(toolCall.Meta)
	metaStr := string(rawMeta)
	if !strings.Contains(metaStr, "(Recommended) 7331") || !strings.Contains(metaStr, "8080") {
		t.Fatalf("meta = %s, want agy options normalized to labels", metaStr)
	}
	if askCalls != 1 {
		t.Fatalf("onAskUser calls = %d, want 1", askCalls)
	}
}

func gzjPermissionRequest(t *testing.T, callID string) acpsdk.RequestPermissionRequest {
	t.Helper()
	return acpsdk.RequestPermissionRequest{
		SessionId: acpsdk.SessionId("agy-session-1"),
		ToolCall: acpsdk.ToolCallUpdate{
			ToolCallId: acpsdk.ToolCallId(callID),
			Title:      acpsdk.Ptr("Run ask_question"),
			RawInput:   agyAskQuestionRawInput(),
		},
		Options: []acpsdk.PermissionOption{
			{OptionId: "allow-once", Name: "(Recommended) 7331", Kind: acpsdk.PermissionOptionKindAllowOnce},
			{OptionId: "allow-once-2", Name: "8080", Kind: acpsdk.PermissionOptionKindAllowOnce},
		},
	}
}

func TestRequestPermissionBindsPendingAntigravityAskQuestion(t *testing.T) {
	proc := &Process{agentName: "antigravity", pendingAskUserByCallID: make(map[string]*pendingAskUser)}
	proc.registerPendingAskUser("call-agy-ask-1", "session-a", []elicitationQuestion{
		{ID: "question_0", Question: "你希望使用 7331 还是 8080 端口？", Options: []string{"(Recommended) 7331", "8080"}},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client := &mindfsClient{proc: proc}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = proc.AnswerElicitation(ctx, "call-agy-ask-1", map[string]string{"q_0": "8080"})
	}()

	resp, err := client.RequestPermission(ctx, gzjPermissionRequest(t, "call-agy-ask-1"))
	if err != nil {
		t.Fatalf("RequestPermission error = %v", err)
	}
	sel := resp.Outcome.Selected
	if sel == nil {
		t.Fatalf("outcome = %#v, want selected allow-once-2", resp.Outcome)
	}
	if sel.OptionId != "allow-once-2" {
		t.Fatalf("optionId = %q, want allow-once-2", sel.OptionId)
	}
}

func TestRequestPermissionDeclinesUnknownAntigravityAsk(t *testing.T) {
	proc := &Process{agentName: "antigravity", pendingAskUserByCallID: make(map[string]*pendingAskUser)}
	client := &mindfsClient{proc: proc}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := client.RequestPermission(ctx, gzjPermissionRequest(t, "call-unknown"))
	if err != nil {
		t.Fatalf("RequestPermission error = %v, want decline without error", err)
	}
	if resp.Outcome.Selected != nil || resp.Outcome.Cancelled == nil {
		t.Fatalf("outcome = %#v, want cancelled", resp.Outcome)
	}
}
