package codex

import (
	"context"
	"errors"
	"testing"

	types "mindfs/server/internal/agent/types"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
)

func TestLCWorkerBoundaryCodexReadOnlyThreadOptions(t *testing.T) {
	workspace := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	gate := types.NewWorkerGate()
	lease, err := gate.Admit(types.WorkerBoundary{
		DelegationID:  "del-codex",
		Actor:         "worker-1",
		Duty:          types.WorkerDutyReadOnly,
		WorkspaceRoot: workspace,
		HomeDir:       home,
	}, "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only: %v", err)
	}
	opts := codexThreadOptions(OpenOptions{
		AgentName:   "codex",
		SessionKey:  "codex-ro",
		Model:       "gpt-5",
		RootPath:    workspace,
		WorkerLease: lease,
	}, nil)
	if opts.SandboxMode != codexsdk.SandboxModeReadOnly {
		t.Fatalf("SandboxMode = %q, want read-only", opts.SandboxMode)
	}
	if opts.NetworkAccessEnabled {
		t.Fatal("NetworkAccessEnabled = true, want false")
	}
	if opts.WebSearchMode != codexsdk.WebSearchModeDisabled {
		t.Fatalf("WebSearchMode = %q, want disabled", opts.WebSearchMode)
	}
	if opts.ApprovalPolicy != codexsdk.ApprovalModeOnRequest {
		t.Fatalf("ApprovalPolicy = %q, want on-request", opts.ApprovalPolicy)
	}
	if opts.WorkingDirectory != workspace {
		t.Fatalf("WorkingDirectory = %q, want %q", opts.WorkingDirectory, workspace)
	}
	if len(opts.AdditionalDirectories) != 0 {
		t.Fatalf("AdditionalDirectories = %v, want none", opts.AdditionalDirectories)
	}
	if opts.ApprovalHandler == nil {
		t.Fatal("ApprovalHandler is nil")
	}
	for _, itemType := range []string{"commandExecution", "fileChange"} {
		decision, err := opts.ApprovalHandler(codexsdk.ApprovalRequest{ItemID: "item-1", ItemType: itemType})
		if err != nil {
			t.Fatalf("%s approval handler error = %v", itemType, err)
		}
		if decision != codexsdk.ApprovalDecisionRejected {
			t.Fatalf("%s decision = %q, want rejected", itemType, decision)
		}
	}

	legacy := codexThreadOptions(OpenOptions{SessionKey: "plain", RootPath: workspace}, nil)
	if legacy.SandboxMode != codexsdk.SandboxModeFullAccess {
		t.Fatalf("legacy SandboxMode = %q, want full-access", legacy.SandboxMode)
	}
	if legacy.ApprovalPolicy != codexsdk.ApprovalModeNever {
		t.Fatalf("legacy ApprovalPolicy = %q, want never", legacy.ApprovalPolicy)
	}
	if legacy.ApprovalHandler == nil {
		t.Fatal("legacy ApprovalHandler is nil")
	}
	decision, err := legacy.ApprovalHandler(codexsdk.ApprovalRequest{ItemID: "legacy", ItemType: "fileChange"})
	if err != nil || decision != codexsdk.ApprovalDecisionApproved {
		t.Fatalf("legacy approval = %q, %v, want approved", decision, err)
	}
}

func TestLCWorkerBoundaryCodexRejectsWriteLeaseBeforeStart(t *testing.T) {
	workspace := t.TempDir()
	gate := types.NewWorkerGate()
	lease, err := gate.Admit(types.WorkerBoundary{
		DelegationID:  "del-codex-write",
		Actor:         "worker-1",
		Duty:          types.WorkerDutyWrite,
		WorkspaceRoot: workspace,
	}, "fake-adapter")
	if err != nil {
		t.Fatalf("admit write: %v", err)
	}
	_, err = (&Runtime{}).OpenSession(context.Background(), OpenOptions{
		SessionKey:  "codex-write",
		RootPath:    workspace,
		WorkerLease: lease,
	})
	if !errors.Is(err, types.ErrWorkerBoundaryUnsupported) {
		t.Fatalf("write lease OpenSession error = %v, want ErrWorkerBoundaryUnsupported", err)
	}

	readLease, err := gate.Admit(types.WorkerBoundary{
		DelegationID:  "del-codex-revoked",
		Actor:         "worker-1",
		Duty:          types.WorkerDutyReadOnly,
		WorkspaceRoot: workspace,
	}, "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only: %v", err)
	}
	if _, err := gate.Revoke("del-codex-revoked", "worker-1"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	_, err = (&Runtime{}).OpenSession(context.Background(), OpenOptions{
		SessionKey:  "codex-revoked",
		RootPath:    workspace,
		WorkerLease: readLease,
	})
	if !errors.Is(err, types.ErrWorkerBoundaryRevoked) {
		t.Fatalf("revoked lease OpenSession error = %v, want ErrWorkerBoundaryRevoked", err)
	}
}
