package kanban

import "testing"

func TestProjectTaskNextStepPriority(t *testing.T) {
	tests := []struct {
		name      string
		progress  map[string]any
		recovery  string
		hasSource bool
		want      string
	}{
		{"verified source", map[string]any{}, "owner_repair", true, "check the issue and request only the indicated correction"},
		{"approval before running", map[string]any{"execution_state": "running"}, "approval_pending", false, "inspect the existing approval or action receipt before taking another action"},
		{"running before ready", map[string]any{"execution_state": "running"}, "ready", true, "wait for current Run nodes and verify their receipts"},
		{"waiting before ready", map[string]any{"execution_state": "waiting"}, "ready", true, "resolve the current Run node waiting condition"},
		{"conflict before ready", map[string]any{"run_state": "conflict"}, "ready", true, "reconcile task and execution Run bindings"},
		{"only ready recommends completion", map[string]any{}, "ready", false, "request completion after verifying acceptance"},
		{"gap does not recommend completion", map[string]any{}, "evidence_missing", false, "inspect acceptance and repair requirements"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := projectTaskAdvice(tc.progress, tc.recovery, tc.hasSource); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
