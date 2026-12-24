package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

type workerBoundaryFixture struct {
	home          string
	workspace     string
	approvalCalls atomic.Int32
	denyApproval  atomic.Bool
}

func newWorkerBoundaryFixture(t *testing.T) *workerBoundaryFixture {
	t.Helper()
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	return &workerBoundaryFixture{home: home, workspace: workspace}
}

func (f *workerBoundaryFixture) approval(_ context.Context, _ agenttypes.WorkerApprovalRequest) (agenttypes.WorkerApprovalDecision, error) {
	f.approvalCalls.Add(1)
	if f.denyApproval.Load() {
		return agenttypes.WorkerApprovalDeny, nil
	}
	return agenttypes.WorkerApprovalAllow, nil
}

func (f *workerBoundaryFixture) boundary(id string, duty agenttypes.WorkerDuty) agenttypes.WorkerBoundary {
	return agenttypes.WorkerBoundary{
		DelegationID:  id,
		Actor:         "worker-1",
		Duty:          duty,
		WorkspaceRoot: f.workspace,
		HomeDir:       f.home,
		Approval:      f.approval,
	}
}

func TestLCWorkerBoundaryReadOnlyRejectsTempWorkspaceWrite(t *testing.T) {
	f := newWorkerBoundaryFixture(t)
	gate := agenttypes.NewWorkerGate()
	lease, err := gate.Admit(f.boundary("del-read-only", agenttypes.WorkerDutyReadOnly), "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only boundary: %v", err)
	}
	defer lease.Release()

	target := filepath.Join(f.workspace, "probe.txt")
	if err := os.WriteFile(target, []byte("before"), 0o600); err != nil {
		t.Fatalf("seed temp file: %v", err)
	}
	err = lease.AuthorizeWrite(context.Background(), target, "Write")
	if !errors.Is(err, agenttypes.ErrWorkerReadOnly) {
		t.Fatalf("read-only write error = %v, want ErrWorkerReadOnly", err)
	}
	if got := f.approvalCalls.Load(); got != 0 {
		t.Fatalf("approval calls = %d, want 0: fake approval must not override read-only", got)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "before" {
		t.Fatalf("temp workspace file changed: %q, %v", data, err)
	}
	if err := lease.AuthorizeTool("Read"); err != nil {
		t.Fatalf("read-only Read tool rejected: %v", err)
	}
	for _, tool := range []string{"Write", "Edit", "Bash", "Task", "WebFetch", "mcp__mindfs_router__dispatch"} {
		if err := lease.AuthorizeTool(tool); !errors.Is(err, agenttypes.ErrWorkerReadOnly) {
			t.Fatalf("%s error = %v, want ErrWorkerReadOnly", tool, err)
		}
	}
}

func TestLCWorkerBoundaryWriteStaysInWorkspaceAndUsesApproval(t *testing.T) {
	f := newWorkerBoundaryFixture(t)
	gate := agenttypes.NewWorkerGate()
	lease, err := gate.Admit(f.boundary("del-write", agenttypes.WorkerDutyWrite), "fake-adapter")
	if err != nil {
		t.Fatalf("admit write boundary: %v", err)
	}
	defer lease.Release()
	ctx := context.Background()

	inside := filepath.Join(f.workspace, "inside.txt")
	if err := lease.AuthorizeWrite(ctx, inside, "Write"); err != nil {
		t.Fatalf("inside workspace write rejected: %v", err)
	}
	if got := f.approvalCalls.Load(); got != 1 {
		t.Fatalf("approval calls = %d, want 1", got)
	}
	if err := os.WriteFile(inside, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write inside workspace: %v", err)
	}

	outside := filepath.Join(f.home, "outside.txt")
	if err := lease.AuthorizeWrite(ctx, outside, "Write"); !errors.Is(err, agenttypes.ErrWorkerWorkspaceOutside) {
		t.Fatalf("outside error = %v, want ErrWorkerWorkspaceOutside", err)
	}
	if got := f.approvalCalls.Load(); got != 1 {
		t.Fatalf("approval calls after outside path = %d, want 1", got)
	}

	link := filepath.Join(f.workspace, "escape")
	if err := os.Symlink(f.home, link); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	if err := lease.AuthorizeWrite(ctx, filepath.Join(link, "escape.txt"), "Write"); !errors.Is(err, agenttypes.ErrWorkerWorkspaceOutside) {
		t.Fatalf("symlink escape error = %v, want ErrWorkerWorkspaceOutside", err)
	}

	f.denyApproval.Store(true)
	denied := filepath.Join(f.workspace, "denied.txt")
	err = lease.AuthorizeWrite(ctx, denied, "Write")
	if !errors.Is(err, agenttypes.ErrWorkerApprovalDenied) {
		t.Fatalf("denied approval error = %v, want ErrWorkerApprovalDenied", err)
	}
	if _, statErr := os.Stat(denied); !os.IsNotExist(statErr) {
		t.Fatalf("denied write target exists: %v", statErr)
	}
}

func TestLCWorkerBoundaryRevocationRejectsOldWriter(t *testing.T) {
	f := newWorkerBoundaryFixture(t)
	gate := agenttypes.NewWorkerGate()
	ctx := context.Background()

	readOnly, err := gate.Admit(f.boundary("del-ro", agenttypes.WorkerDutyReadOnly), "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only: %v", err)
	}
	child, err := gate.DeriveChildLease(readOnly, "child-process")
	if err != nil {
		t.Fatalf("derive child lease: %v", err)
	}
	if child.Duty() != agenttypes.WorkerDutyReadOnly {
		t.Fatalf("child duty = %q, want read-only", child.Duty())
	}
	if _, err := gate.Revoke("del-ro", "wrong-actor"); !errors.Is(err, agenttypes.ErrWorkerBoundaryInvalid) {
		t.Fatalf("revoke by wrong actor = %v, want ErrWorkerBoundaryInvalid", err)
	}
	if err := readOnly.AuthorizeTool("Read"); err != nil {
		t.Fatalf("wrong actor revoke changed active lease: %v", err)
	}
	rev, err := gate.Revoke("del-ro", "worker-1")
	if err != nil {
		t.Fatalf("revoke read-only: %v", err)
	}
	if rev.PendingWriters != 0 || !rev.Isolated || rev.RevokedLeases < 2 {
		t.Fatalf("read-only revocation = %+v, want isolated with parent and child revoked", rev)
	}
	if err := readOnly.AuthorizeWrite(ctx, filepath.Join(f.workspace, "old.txt"), "Write"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("old read-only lease error = %v, want ErrWorkerBoundaryRevoked", err)
	}
	if err := child.AuthorizeTool("Read"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("child lease error = %v, want ErrWorkerBoundaryRevoked", err)
	}
	if _, err := gate.Admit(f.boundary("del-ro", agenttypes.WorkerDutyReadOnly), "fake-adapter"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("re-admit revoked delegation = %v, want ErrWorkerBoundaryRevoked", err)
	}
	if _, err := gate.DeriveChildLease(readOnly, "late-child"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("derive child after revoke = %v, want ErrWorkerBoundaryRevoked", err)
	}
	fresh, err := gate.Admit(f.boundary("del-ro-2", agenttypes.WorkerDutyReadOnly), "fake-adapter")
	if err != nil {
		t.Fatalf("new delegation after revocation rejected: %v", err)
	}
	fresh.Release()

	writer, err := gate.Admit(f.boundary("del-w1", agenttypes.WorkerDutyWrite), "fake-adapter")
	if err != nil {
		t.Fatalf("admit writer: %v", err)
	}
	if err := writer.AuthorizeWrite(ctx, filepath.Join(f.workspace, "one.txt"), "Write"); err != nil {
		t.Fatalf("first writer write: %v", err)
	}
	if _, err := gate.Admit(f.boundary("del-w2", agenttypes.WorkerDutyWrite), "fake-adapter"); !errors.Is(err, agenttypes.ErrWorkerWriterConflict) {
		t.Fatalf("second writer admission = %v, want ErrWorkerWriterConflict", err)
	}
	revWriter, err := gate.Revoke("del-w1", "worker-1")
	if err != nil {
		t.Fatalf("revoke writer: %v", err)
	}
	if revWriter.PendingWriters != 1 || revWriter.Isolated {
		t.Fatalf("writer revocation = %+v, want pending old writer not yet isolated", revWriter)
	}
	late := filepath.Join(f.workspace, "late.txt")
	if err := writer.AuthorizeWrite(ctx, late, "Write"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("revoked writer error = %v, want ErrWorkerBoundaryRevoked", err)
	}
	if _, statErr := os.Stat(late); !os.IsNotExist(statErr) {
		t.Fatalf("revoked writer target exists: %v", statErr)
	}
	if _, err := gate.Admit(f.boundary("del-w2", agenttypes.WorkerDutyWrite), "fake-adapter"); !errors.Is(err, agenttypes.ErrWorkerWriterConflict) {
		t.Fatalf("rebind before old writer release = %v, want ErrWorkerWriterConflict", err)
	}
	writer.Release()
	status, err := gate.Status("del-w1")
	if err != nil {
		t.Fatalf("writer status: %v", err)
	}
	if status.PendingWriters != 0 || !status.Isolated {
		t.Fatalf("writer status after release = %+v, want isolated", status)
	}
	replacement, err := gate.Admit(f.boundary("del-w3", agenttypes.WorkerDutyWrite), "fake-adapter")
	if err != nil {
		t.Fatalf("admit replacement writer: %v", err)
	}
	defer replacement.Release()
	if err := replacement.AuthorizeWrite(ctx, filepath.Join(f.workspace, "three.txt"), "Write"); err != nil {
		t.Fatalf("replacement writer write: %v", err)
	}
}
