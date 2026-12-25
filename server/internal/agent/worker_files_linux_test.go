package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/agent/claude"
	at "mindfs/server/internal/agent/types"
)

func TestWorkerFilesOnly(t *testing.T) {
	p := newWorkerBoundaryTestPool(t, Definition{Name: "claude", Protocol: ProtocolClaudeSDK})
	var captured claude.OpenOptions
	p.openClaudeSession = func(_ context.Context, op claude.OpenOptions) (at.Session, error) {
		captured = op
		return &workerBoundaryFakeSession{}, nil
	}
	root := t.TempDir()
	out := filepath.Join(root, "out.txt")
	if err := os.WriteFile(out, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "other")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	grants := 0
	spec := &at.WorkerBoundary{Actor: "worker", DelegationID: "run-1", WorkspaceRoot: root, Duty: at.WorkerDutyWrite, Files: []string{"out.txt", "link"}, Approval: func(_ context.Context, req at.WorkerApprovalRequest) (at.WorkerApprovalDecision, error) {
		grants++
		if req.Path != "out.txt" {
			return at.WorkerApprovalDeny, nil
		}
		return at.WorkerApprovalAllow, nil
	}}
	_, err := p.GetOrCreate(t.Context(), at.OpenSessionInput{AgentName: "claude", SessionKey: "s", WorkerBoundary: spec})
	if err != nil {
		t.Fatal(err)
	}
	if captured.ToolPolicy == nil || captured.ToolPolicy.Allows("Bash") || captured.ToolPolicy.Allows("Edit") || *captured.ToolPolicy.BuiltinTools != "" || len(captured.Tools) != 2 {
		t.Fatal("unexpected worker tool surface")
	}
	for _, tool := range captured.Tools {
		if err := captured.WorkerLease.AuthorizeTool(at.RouterToolPrefix + tool.Name); err != nil {
			t.Fatal(err)
		}
	}
	spec.Files[0] = "other"
	read, write := captured.Tools[0], captured.Tools[1]
	if got, err := read.Handler(t.Context(), json.RawMessage(`{"path":"out.txt"}`)); err != nil || got != "old" {
		t.Fatalf("%q %v", got, err)
	}
	for _, name := range []string{"../other", "link", ".mindfs/session", "other", "/etc/passwd"} {
		body, _ := json.Marshal(map[string]string{"path": name, "content": "new"})
		if _, err := write.Handler(t.Context(), body); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	body := json.RawMessage(`{"path":"out.txt","content":"new"}`)
	if _, err := write.Handler(t.Context(), body); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "new" || grants == 0 {
		t.Fatal("write missing")
	}
	if _, err := p.RevokeWorker("run-1", "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := write.Handler(t.Context(), body); !errors.Is(err, at.ErrWorkerBoundaryRevoked) {
		t.Fatalf("stale lease: %v", err)
	}
}
