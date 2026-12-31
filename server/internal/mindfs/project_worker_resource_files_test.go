//go:build linux

package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func TestWorkerResourceFilesApproved(t *testing.T) {
	t.Run("same-project", func(t *testing.T) { testApprovedWorkerResource(t, false) })
	t.Run("shared-database", func(t *testing.T) { testApprovedWorkerResource(t, true) })
}
func testApprovedWorkerResource(t *testing.T, shared bool) {
	f, source, request := newWorkerResourceFixture(t, shared)
	g, err := f.svc.ResolveWorkerResource(t.Context(), source, request)
	must(t, err, "grant")
	root := g.RootPath
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "docs", "note.md")
	if err := os.WriteFile(file, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(root, "docs", "link.md")); err != nil {
		t.Fatal(err)
	}
	gate := types.NewWorkerGate()
	lease, err := gate.Admit(types.WorkerBoundary{DelegationID: source.DelegationID, Actor: source.SessionKey, WorkspaceRoot: t.TempDir(), Duty: types.WorkerDutyWrite, Files: []string{"output.txt"}, Approval: func(context.Context, types.WorkerApprovalRequest) (types.WorkerApprovalDecision, error) {
		return types.WorkerApprovalAllow, nil
	}, ResourceHandler: func(ctx context.Context, op types.WorkerResourceOperation) (string, error) {
		return f.svc.ExecuteWorkerResource(ctx, source, op, func() bool { return true })
	}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	tools, _ := lease.FileTools()
	invoke := func(op types.WorkerResourceOperation) (string, error) {
		raw, err := json.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		return tools[2].Handler(t.Context(), raw)
	}
	read := types.WorkerResourceOperation{Action: "read", RequestID: request.RequestID, Path: "note.md"}
	result, err := invoke(read)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if json.Unmarshal([]byte(result), &got) != nil || got["content"] != "before" || len(got["version"]) != 64 {
		t.Fatalf("read: %s", result)
	}
	for _, bad := range []string{"../note.md", "link.md", "secret.md", "AGENTS.md"} {
		if _, err := invoke(types.WorkerResourceOperation{Action: "read", RequestID: request.RequestID, Path: bad}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	snapshot := types.WorkerResourceOperation{Action: "check", Check: "wc -c", Path: read.Path, RequestID: read.RequestID, Version: got["version"]}
	if os.Getenv("MINDFS_TEST_ISOLATED_CHECKS") == "1" {
		out, err := invoke(snapshot)
		var check map[string]string
		if err != nil || json.Unmarshal([]byte(out), &check) != nil || check["result"] != "6" || check["version"] != snapshot.Version {
			t.Fatalf("isolated check: %q %v", out, err)
		}
	}
	for _, path := range []string{"../note.md", "link.md", "AGENTS.md"} {
		bad := snapshot
		bad.Path = path
		if _, err := invoke(bad); err == nil {
			t.Errorf("checked %s", path)
		}
	}
	content := "after"
	write := types.WorkerResourceOperation{Action: "write", RequestID: request.RequestID, OperationID: "write-1", Path: "note.md", Version: got["version"], Content: &content}
	if result, err := invoke(write); err != nil {
		t.Fatalf("write %q: %v", result, err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != content {
		t.Fatalf("content %q %v", data, err)
	}
	status, err := invoke(types.WorkerResourceOperation{Action: "status", RequestID: request.RequestID, OperationID: "write-1"})
	if err != nil || json.Unmarshal([]byte(status), &got) != nil || got["state"] != "published" {
		t.Fatalf("receipt %s %v", status, err)
	}
	if _, err := invoke(snapshot); err == nil {
		t.Fatal("stale snapshot accepted")
	}
	write.OperationID = "write-2"
	if _, err := invoke(write); err == nil {
		t.Fatal("stale version accepted")
	}
	if _, err := gate.Revoke(source.DelegationID, source.SessionKey); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke(read); err == nil {
		t.Fatal("revoked lease read")
	}
	snapshot.Version = projectPayloadHash(content)
	if _, err := invoke(snapshot); err == nil {
		t.Fatal("revoked check accepted")
	}
}

// Keep the test child alive after it reads the snapshot so revocation cannot
// accidentally be tested only by the final check after normal process exit.
func TestWorkerSnapshotRevocationDuringChild(t *testing.T) {
	requireSnapshotHost(t)
	f, source, op := newWorkerResourceFixture(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd, err := snapshotCommand(ctx, "wc -c", "before")
	must(t, err, "snapshot")
	cmd.Args[len(cmd.Args)-1] = `/bin/sh -c '/wc -c < /input && echo ready >&2 && while :; do :; done'`
	var ready atomic.Bool
	cmd.Stderr = snapshotReadyWriter{&ready}
	revoked := false
	validate := func() error {
		if ready.Load() && !revoked {
			revokeWorkerResource(t, f, source, op)
			revoked = true
		}
		grant, err := f.svc.ResolveWorkerResource(ctx, source, op)
		if err != nil {
			return err
		}
		if grant.State != "allowed" {
			return types.ErrWorkerBoundaryRevoked
		}
		return nil
	}
	got, err := runSnapshot(ctx, cancel, cmd, "wc -c", "before", validate)
	if !revoked || got != "" || err == nil || errors.Is(err, context.DeadlineExceeded) || cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatalf("revoked=%v output=%q state=%v err=%v", revoked, got, cmd.ProcessState, err)
	}
}

type snapshotReadyWriter struct{ ready *atomic.Bool }

func (w snapshotReadyWriter) Write(b []byte) (int, error) {
	if string(b) == "ready\n" {
		w.ready.Store(true)
	}
	return len(b), nil
}
