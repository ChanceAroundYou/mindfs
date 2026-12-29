package acp

import (
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	types "mindfs/server/internal/agent/types"
)

func TestAGYDispatchMarkerOnlyForInvokeSubagent(t *testing.T) {
	for _, tc := range []struct {
		title string
		kind  acpsdk.ToolKind
		want  bool
	}{
		{"Run invoke_subagent", acpsdk.ToolKindOther, true},
		{"Run define_subagent", acpsdk.ToolKindOther, false},
		{"Run invoke_subagent", acpsdk.ToolKindExecute, false},
	} {
		ev := convertEvent(SessionUpdate{Type: UpdateTypeToolCall, Raw: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{ToolCallId: "x", Title: tc.title, Kind: tc.kind, Status: acpsdk.ToolCallStatusInProgress}}}, nil)
		call := ev.Data.(types.ToolCall)
		got, _ := call.Meta["agy_subagent_dispatch"].(bool)
		if got != tc.want {
			t.Errorf("%q %q: marker = %v", tc.title, tc.kind, got)
		}
	}
}
