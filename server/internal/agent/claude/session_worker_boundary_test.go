package claude

import (
	"context"
	"errors"
	"strings"
	"testing"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func TestLCWorkerBoundaryClaudeReadOnlyToolGate(t *testing.T) {
	workspace := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	gate := types.NewWorkerGate()
	lease, err := gate.Admit(types.WorkerBoundary{
		DelegationID:  "del-claude",
		Actor:         "worker-1",
		Duty:          types.WorkerDutyReadOnly,
		WorkspaceRoot: workspace,
		HomeDir:       home,
	}, "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only: %v", err)
	}

	s := newAskUserTestSession()
	s.toolPolicy = types.WorkerReadOnlyToolPolicy()
	s.workerLease = lease
	for _, name := range []string{"Read", "Grep", "Glob"} {
		result := s.handleCanUseTool(context.Background(), claudeagent.ToolPermissionRequest{ToolName: name})
		if _, ok := result.(claudeagent.PermissionAllow); !ok {
			t.Fatalf("%s = %#v, want PermissionAllow", name, result)
		}
	}
	for _, name := range []string{
		"Write", "Edit", "MultiEdit", "NotebookEdit", "Bash", "Task", "Agent",
		"WebFetch", "WebSearch", "AskUserQuestion", types.RouterToolPrefix + "dispatch",
	} {
		result := s.handleCanUseTool(context.Background(), claudeagent.ToolPermissionRequest{ToolName: name})
		if _, ok := result.(claudeagent.PermissionDeny); !ok {
			t.Fatalf("%s = %#v, want PermissionDeny", name, result)
		}
	}

	if _, err := gate.Revoke("del-claude", "worker-1"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	revoked := s.handleCanUseTool(context.Background(), claudeagent.ToolPermissionRequest{ToolName: "Read"})
	deny, ok := revoked.(claudeagent.PermissionDeny)
	if !ok {
		t.Fatalf("revoked Read = %#v, want PermissionDeny", revoked)
	}
	if !strings.Contains(deny.Reason, "revoked") {
		t.Fatalf("revoked Read reason = %q, want revoked", deny.Reason)
	}

	plain := newAskUserTestSession()
	if _, ok := plain.handleCanUseTool(context.Background(), claudeagent.ToolPermissionRequest{ToolName: "Bash"}).(claudeagent.PermissionAllow); !ok {
		t.Fatal("unmanaged session must keep allowing Bash")
	}
	if err := lease.AuthorizeTool("Read"); !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("lease after revoke = %v, want ErrWorkerBoundaryRevoked", err)
	}
}

func TestLCWorkerBoundaryClaudeReadOnlyBuiltinSubset(t *testing.T) {
	policy := types.WorkerReadOnlyToolPolicy()
	builtin := builtinToolsOf(policy)
	if builtin == nil || *builtin != "Read,Grep,Glob" {
		t.Fatalf("builtin tools = %v, want Read,Grep,Glob", builtin)
	}
	options := claudeagent.DefaultOptions()
	for _, apply := range appendClaudeExtraArgs(nil, "", "", builtin) {
		apply(&options)
	}
	got := options.ExtraArgs["tools"]
	if got == nil || *got != "Read,Grep,Glob" {
		t.Fatalf("--tools = %v, want Read,Grep,Glob", got)
	}
}
