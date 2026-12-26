package kanban

import (
	"strings"
	"testing"

	"mindfs/internal/dispatch"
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
			// 两档都没写 = harness 全局默认；这是允许的执行档，不再是缺数据。
			name:    "empty model means harness default",
			profile: WorkflowNodeAgentProfile{Agent: "claude"},
		},
		{
			// 显式 default 是用户选择的 harness 自动默认，不查 allowlist。
			name:    "explicit default sentinel passes",
			profile: WorkflowNodeAgentProfile{Agent: "claude", Model: "default"},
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
			name:    "known model alias passes",
			profile: WorkflowNodeAgentProfile{Agent: "claude", Model: "sonnet"},
		},
		{
			name:    "codex model on codex agent passes",
			profile: WorkflowNodeAgentProfile{Agent: "codex", Model: "gpt-6.2-sol"},
		},
		{
			name:    "explicit Codex Astra 6.3 passes",
			profile: WorkflowNodeAgentProfile{Agent: "codex", Model: "gpt-6.3-astra"},
		},
		{
			name:    "unknown Codex Astra variant rejected",
			profile: WorkflowNodeAgentProfile{Agent: "codex", Model: "gpt-6.3-astra-unknown"},
			wantErr: "rejected",
		},
		{
			name:    "claude model rejected on codex agent",
			profile: WorkflowNodeAgentProfile{Agent: "codex", Model: "opus"},
			wantErr: "rejected",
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
			profile: WorkflowNodeAgentProfile{Agent: "custom", Model: "sonnet"},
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

// The workflow guard must enforce exactly the dispatch manifest for concrete
// Claude models: short aliases, family names, full ids and the per-entry [1m]
// rule. Empty/default are the only deliberate divergence — the guard treats
// them as "let the harness choose" before any allowlist lookup.
func TestValidateWorkflowNodeModelAgreesWithDispatchManifest(t *testing.T) {
	models := []string{
		"of", "op", "os", "ok", "fable", "opus", "sonnet", "haiku", "OP[1M]",
		"claude-fable-5-1", "claude-opus-5-5", "claude-sonnet-5",
		"claude-haiku-4-5", "claude-haiku-4-5-20251001",
		"claude-opus-5-5[1m]", "claude-haiku-4-5-20251001[1m]",
		"gpt-6.2-sol", "gpt-4o",
	}
	for _, model := range models {
		guardErr := validateWorkflowNodeModel(WorkflowNodeAgentProfile{Agent: "claude", Model: model}, "", "n1")
		_, dispatchErr := dispatch.ValidateModel("claude", model)
		if (guardErr == nil) != (dispatchErr == nil) {
			t.Errorf("model %q: guard err=%v, dispatch err=%v", model, guardErr, dispatchErr)
		}
	}
	for _, model := range []string{"", "default", " Default "} {
		if err := validateWorkflowNodeModel(WorkflowNodeAgentProfile{Agent: "claude", Model: model}, "", "n1"); err != nil {
			t.Errorf("harness default %q rejected: %v", model, err)
		}
	}
}
