package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"mindfs/server/internal/agent/claude"
	at "mindfs/server/internal/agent/types"
)

func TestWorkerResourceToolIsBoundAndRevoked(t *testing.T) {
	p := newWorkerBoundaryTestPool(t, Definition{Name: "claude", Protocol: ProtocolClaudeSDK})
	var captured claude.OpenOptions
	p.openClaudeSession = func(_ context.Context, op claude.OpenOptions) (at.Session, error) {
		captured = op
		return &workerBoundaryFakeSession{}, nil
	}
	calls := 0
	spec := &at.WorkerBoundary{Actor: "worker", DelegationID: "resource", WorkspaceRoot: t.TempDir(), Duty: at.WorkerDutyWrite, Files: []string{"out.txt"}, Approval: func(context.Context, at.WorkerApprovalRequest) (at.WorkerApprovalDecision, error) {
		return at.WorkerApprovalAllow, nil
	}, ResourceHandler: func(ctx context.Context, op at.WorkerResourceOperation) (string, error) {
		calls++
		if op.Action == "write" {
			return "written", at.PublishWorkerResource(ctx, func() error { return nil })
		}
		return "pending", nil
	}}
	if _, err := p.GetOrCreate(t.Context(), at.OpenSessionInput{AgentName: "claude", SessionKey: "s", WorkerBoundary: spec}); err != nil {
		t.Fatal(err)
	}
	if len(captured.Tools) != 3 || captured.ToolPolicy.Allows("Bash") || captured.ToolPolicy.Allows("Read") {
		t.Fatal("unexpected tool surface")
	}
	tool := captured.Tools[2]
	if err := captured.WorkerLease.AuthorizeTool(at.RouterToolPrefix + tool.Name); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"action":"request","project_id":"p","directory":"../secret","mode":"read","purpose":"test"}`, `{"action":"read","request_id":"r","path":"/etc/passwd"}`, `{"action":"status","request_id":"r","user_id":"other"}`, `{"action":"write","request_id":"r","path":"doc.md","content":"x"}`} {
		if _, err := tool.Handler(t.Context(), json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if calls != 0 {
		t.Fatal("invalid request reached gateway")
	}
	if _, err := tool.Handler(t.Context(), json.RawMessage(`{"action":"request","project_id":"p","directory":"docs","mode":"write","purpose":"review"}`)); err != nil {
		t.Fatal(err)
	}
	write, _ := json.Marshal(map[string]string{"action": "write", "request_id": "r", "operation_id": "op", "path": "doc.md", "version": strings.Repeat("a", 64), "content": "new"})
	if result, err := tool.Handler(t.Context(), write); err != nil || result != "written" {
		t.Fatalf("write: %q %v", result, err)
	}
	if _, err := p.RevokeWorker("resource", "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Handler(t.Context(), json.RawMessage(`{"action":"status","request_id":"r"}`)); !errors.Is(err, at.ErrWorkerBoundaryRevoked) {
		t.Fatalf("stale tool: %v", err)
	}
	if calls != 2 {
		t.Fatal("revoked call reached gateway")
	}
}
