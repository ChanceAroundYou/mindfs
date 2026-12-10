package kanban

import (
	"strings"
	"testing"
)

func TestValidateWorkflowNodeModel(t *testing.T) {
	fallbackDrop := `{"table":"v1","connector":"codex","fallback":true,"dropped_harness_knobs":true}`
	cases := []struct {
		name    string
		profile WorkflowNodeAgentProfile
		basis   string
		wantErr string // substring expected in the error; empty means no error
	}{
		{
			name:    "empty model rejected",
			profile: WorkflowNodeAgentProfile{Agent: "claude"},
			wantErr: "no explicit model",
		},
		{
			name:    "implicit default rejected",
			profile: WorkflowNodeAgentProfile{Agent: "claude", Model: "default"},
			wantErr: "rejected",
		},
		{
			name:    "model not in allowlist rejected",
			profile: WorkflowNodeAgentProfile{Agent: "claude", Model: "gpt-4o"},
			wantErr: "rejected",
		},
		{
			name:    "codex slug on claude harness rejected",
			profile: WorkflowNodeAgentProfile{Agent: "claude", Model: "gpt-6.2-sol"},
			wantErr: "rejected",
		},
		{
			name:    "known harness alias passes",
			profile: WorkflowNodeAgentProfile{Agent: "claude", Model: "sonnet"},
		},
		{
			name:    "codex model on codex harness passes",
			profile: WorkflowNodeAgentProfile{Agent: "codex", Model: "gpt-6.2-sol"},
		},
		{
			name:    "explicit harness wins over agent",
			profile: WorkflowNodeAgentProfile{Agent: "codex", Harness: "claude", Model: "opus"},
		},
		{
			// Explicit model without a declared connector keeps the inheritance
			// path working: nothing defaults silently, and there is no manifest to
			// look up.
			name:    "explicit model with no connector passes",
			profile: WorkflowNodeAgentProfile{Model: "sonnet"},
		},
		{
			// A capability fallback that dropped an authored model is an audited
			// engine decision recorded in the basis, not an omitted model.
			name:    "empty model dropped by capability fallback passes",
			profile: WorkflowNodeAgentProfile{Agent: "codex"},
			basis:   fallbackDrop,
		},
		{
			name:    "unknown declared connector fails closed",
			profile: WorkflowNodeAgentProfile{Harness: "custom", Model: "sonnet"},
			wantErr: "unknown harness",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateWorkflowNodeModel(tc.profile, tc.basis, "n1")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected pass, got error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q missing substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}