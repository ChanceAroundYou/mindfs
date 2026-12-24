package acp

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	types "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

func newWorkerBoundaryACPProcess(agentName string, lease *types.WorkerLease) (*Process, *mindfsClient) {
	proc := &Process{
		agentName:    agentName,
		sessions:     map[string]*sessionState{},
		sessionsByID: map[string]*sessionState{},
	}
	state := &sessionState{ID: acpsdk.SessionId("acp-sess-1")}
	state.setWorkerLease(lease)
	proc.sessions["acp-key-1"] = state
	proc.sessionsByID["acp-sess-1"] = state
	return proc, &mindfsClient{proc: proc}
}

func workerACPKind(kind acpsdk.ToolKind) *acpsdk.ToolKind {
	return &kind
}

func workerACPPermissionRequest(kind acpsdk.ToolKind, options []acpsdk.PermissionOption) acpsdk.RequestPermissionRequest {
	return acpsdk.RequestPermissionRequest{
		SessionId: acpsdk.SessionId("acp-sess-1"),
		ToolCall: acpsdk.ToolCallUpdate{
			ToolCallId: acpsdk.ToolCallId("call-1"),
			Kind:       workerACPKind(kind),
		},
		Options: options,
	}
}

func workerACPAllowAndRejectOptions() []acpsdk.PermissionOption {
	return []acpsdk.PermissionOption{
		{OptionId: "allow", Name: "Allow", Kind: acpsdk.PermissionOptionKindAllowOnce},
		{OptionId: "reject", Name: "Reject", Kind: acpsdk.PermissionOptionKindRejectOnce},
	}
}

func TestLCWorkerBoundaryACPReadOnlyPermissionAndFileGate(t *testing.T) {
	workspace := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	gate := types.NewWorkerGate()
	lease, err := gate.Admit(types.WorkerBoundary{
		DelegationID:  "del-acp",
		Actor:         "worker-1",
		Duty:          types.WorkerDutyReadOnly,
		WorkspaceRoot: workspace,
		HomeDir:       home,
	}, "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only: %v", err)
	}
	proc, client := newWorkerBoundaryACPProcess("dsh", lease)
	ctx := context.Background()
	options := workerACPAllowAndRejectOptions()

	// Even if the agent auto-approves writes (fake approval allow option), a
	// managed read-only session must reject edit/execute/delete/move/fetch/other.
	for _, kind := range []acpsdk.ToolKind{
		acpsdk.ToolKindEdit, acpsdk.ToolKindExecute, acpsdk.ToolKindDelete,
		acpsdk.ToolKindMove, acpsdk.ToolKindFetch, acpsdk.ToolKindSwitchMode, acpsdk.ToolKindOther,
	} {
		resp, err := client.RequestPermission(ctx, workerACPPermissionRequest(kind, options))
		if err != nil {
			t.Fatalf("%s permission error = %v", kind, err)
		}
		if resp.Outcome.Selected == nil || resp.Outcome.Selected.OptionId != "reject" {
			t.Fatalf("%s outcome = %#v, want reject", kind, resp.Outcome)
		}
	}
	for _, kind := range []acpsdk.ToolKind{acpsdk.ToolKindRead, acpsdk.ToolKindSearch, acpsdk.ToolKindThink} {
		resp, err := client.RequestPermission(ctx, workerACPPermissionRequest(kind, options))
		if err != nil {
			t.Fatalf("%s permission error = %v", kind, err)
		}
		if resp.Outcome.Selected == nil || resp.Outcome.Selected.OptionId != "allow" {
			t.Fatalf("%s outcome = %#v, want allow", kind, resp.Outcome)
		}
	}
	allowOnly := []acpsdk.PermissionOption{{OptionId: "allow", Name: "Allow", Kind: acpsdk.PermissionOptionKindAllowOnce}}
	resp, err := client.RequestPermission(ctx, workerACPPermissionRequest(acpsdk.ToolKindEdit, allowOnly))
	if err != nil {
		t.Fatalf("edit with allow-only options error = %v", err)
	}
	if resp.Outcome.Selected != nil || resp.Outcome.Cancelled == nil {
		t.Fatalf("edit with allow-only options outcome = %#v, want cancelled", resp.Outcome)
	}

	target := filepath.Join(workspace, "acp.txt")
	_, err = client.WriteTextFile(ctx, acpsdk.WriteTextFileRequest{
		SessionId: acpsdk.SessionId("acp-sess-1"),
		Path:      target,
		Content:   "x",
	})
	if !errors.Is(err, types.ErrWorkerReadOnly) {
		t.Fatalf("write file error = %v, want ErrWorkerReadOnly", err)
	}
	if _, err := client.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{
		SessionId: acpsdk.SessionId("acp-sess-1"),
		Path:      filepath.Join(workspace, "input.txt"),
	}); err != nil {
		t.Fatalf("read file in read-only session: %v", err)
	}

	if _, err := gate.Revoke("del-acp", "worker-1"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	resp, err = client.RequestPermission(ctx, workerACPPermissionRequest(acpsdk.ToolKindRead, options))
	if err != nil {
		t.Fatalf("revoked read permission error = %v", err)
	}
	if resp.Outcome.Selected != nil && resp.Outcome.Selected.OptionId == "allow" {
		t.Fatalf("revoked read outcome = %#v, must not allow", resp.Outcome)
	}
	_, err = client.WriteTextFile(ctx, acpsdk.WriteTextFileRequest{
		SessionId: acpsdk.SessionId("acp-sess-1"),
		Path:      target,
		Content:   "x",
	})
	if !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("write after revoke error = %v, want ErrWorkerBoundaryRevoked", err)
	}
	if _, err := client.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{
		SessionId: acpsdk.SessionId("acp-sess-1"),
		Path:      filepath.Join(workspace, "input.txt"),
	}); !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("read after revoke error = %v, want ErrWorkerBoundaryRevoked", err)
	}
	_ = proc
}

func TestLCWorkerBoundaryACPUnmanagedKeepsLegacyAutoApprove(t *testing.T) {
	_, client := newWorkerBoundaryACPProcess("dsh", nil)
	ctx := context.Background()
	resp, err := client.RequestPermission(ctx, workerACPPermissionRequest(acpsdk.ToolKindEdit, workerACPAllowAndRejectOptions()))
	if err != nil {
		t.Fatalf("unmanaged permission error = %v", err)
	}
	if resp.Outcome.Selected == nil || resp.Outcome.Selected.OptionId != "allow" {
		t.Fatalf("unmanaged outcome = %#v, want allow", resp.Outcome)
	}
	if _, err := client.WriteTextFile(ctx, acpsdk.WriteTextFileRequest{
		SessionId: acpsdk.SessionId("acp-sess-1"),
		Path:      filepath.Join(t.TempDir(), "plain.txt"),
		Content:   "x",
	}); err != nil {
		t.Fatalf("unmanaged write file changed: %v", err)
	}
	if _, err := client.ReadTextFile(ctx, acpsdk.ReadTextFileRequest{
		SessionId: acpsdk.SessionId("acp-sess-1"),
		Path:      "/tmp/plain.txt",
	}); err != nil {
		t.Fatalf("unmanaged read file changed: %v", err)
	}
}

func TestLCWorkerBoundaryACPAntigravityReadOnlyGate(t *testing.T) {
	workspace := t.TempDir()
	gate := types.NewWorkerGate()
	lease, err := gate.Admit(types.WorkerBoundary{
		DelegationID:  "del-agy",
		Actor:         "worker-1",
		Duty:          types.WorkerDutyReadOnly,
		WorkspaceRoot: workspace,
	}, "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only: %v", err)
	}
	_, client := newWorkerBoundaryACPProcess("antigravity", lease)
	resp, err := client.RequestPermission(context.Background(), workerACPPermissionRequest(acpsdk.ToolKindExecute, workerACPAllowAndRejectOptions()))
	if err != nil {
		t.Fatalf("antigravity permission error = %v", err)
	}
	if resp.Outcome.Selected == nil || resp.Outcome.Selected.OptionId != "reject" {
		t.Fatalf("antigravity managed outcome = %#v, want reject", resp.Outcome)
	}
}
