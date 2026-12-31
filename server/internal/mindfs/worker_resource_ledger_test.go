package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
)

func newWorkerResourceFixture(t *testing.T, shared bool) (*lcCloseoutFixture, WorkerResourceSource, types.WorkerResourceOperation) {
	t.Helper()
	f := forceCloseFixture(t, "task-a")
	ctx := t.Context()
	src := WorkerResourceSource{Workspace: t.TempDir(), RootID: f.rootID, TaskID: f.tasks["task-a"], UserID: f.svc.ApprovalUser(), NodeRunID: "node-closeout", SessionKey: "worker-A", DelegationID: "wf-resource", ApprovalID: "files-approved"}
	f.svc.SetProjectDialogReadGrantSource(&ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: src.UserID, RootPath: f.store.root.RootPath, RootInstance: f.ref.RootInstance, ProjectID: f.ref.ProjectID, Capability: lcVerifiedReadCap(), DecisionVersion: 1, MandateGeneration: 1}})
	f.svc.WriterGate = NewWriterGate()
	target := f.ref
	if shared {
		// Two independent store handles share one on-device SQLite database.
		root := fs.NewRootInfo("target", "target", t.TempDir())
		other, err := NewTaskStore(f.store.root)
		must(t, err, "second handle")
		other.root = root
		t.Cleanup(func() { other.db.Close() })
		f.svc.Roots = multiRootProvider{f.rootID: f.store.root, root.ID: root}
		f.svc.stores[root.ID] = other
		target.RootID, target.ProjectID, target.RootInstance = root.ID, "target-project", "other-instance"
		_, err = f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: root.ID, Ref: target, ContextKey: ProjectMainContextKey, OwnerID: "other-owner"})
		must(t, err, "other main")
	}
	f.svc.SetWorkerResourceResolver(func(ctx context.Context, ref projectref.ProjectRef, id string) (projectref.ProjectRef, error) {
		if id != target.ProjectID || ref != f.ref {
			return projectref.ProjectRef{}, ErrProjectActionNotAuthorized
		}
		return target, nil
	})
	_, err := f.store.db.Exec("UPDATE tasks SET status='running' WHERE id=?", src.TaskID)
	must(t, err, "running")
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET status='running',session_key=?,execution_gen=3 WHERE id=?", src.SessionKey, src.NodeRunID)
	must(t, err, "session")
	must(t, f.svc.BindStopScopeWorker(ctx, src.RootID, src.TaskID, src.NodeRunID, src.DelegationID, src.SessionKey), "lease")
	_, err = f.store.db.Exec(`INSERT INTO pending_asks(id,root_id,task_id,source,kind,action_kind,decision_id,user_id,status,decided_by,created_at,updated_at) VALUES(?,?,?,'action_gate','approval','worker_files',?,?,'approved',?,'now','now')`, src.ApprovalID, src.RootID, src.TaskID, src.DelegationID, src.UserID, PendingAskActorUser)
	must(t, err, "files approval")
	request := types.WorkerResourceOperation{Action: "request", ProjectID: target.ProjectID, Directory: "docs", Purpose: "核实文档并修正术语", Mode: "write"}
	same := src
	targetRoot, err := f.svc.Roots.GetRoot(target.RootID)
	must(t, err, "target root")
	same.Workspace = targetRoot.RootPath
	if _, err := f.svc.ResolveWorkerResource(ctx, same, request); err == nil {
		t.Fatal("worker could request a second lease on its own workspace")
	}
	grant, err := f.svc.ResolveWorkerResource(ctx, src, request)
	must(t, err, "new resource request")
	if grant.State != "pending" {
		t.Fatal(grant)
	}
	again, err := f.svc.ResolveWorkerResource(ctx, src, request)
	if err != nil || again != grant {
		t.Fatalf("replay %+v %v", again, err)
	}
	op := types.WorkerResourceOperation{Action: "status", RequestID: grant.RequestID}
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		if !strings.Contains(fmt.Sprint(req), op.RequestID) {
			return errors.New("resource request missing from owner event")
		}
		for _, tool := range req.Tools {
			if tool.Name != "project_manage" {
				continue
			}
			raw, _ := json.Marshal(map[string]any{"task": src.TaskID, "management": map[string]string{"op": "allow_resource", "entry": "普通项目资料，限请求目录", "request_id": op.RequestID}})
			result, err := tool.Handler(ctx, raw)
			if err != nil || !strings.Contains(result, `"state":"allowed"`) {
				return fmt.Errorf("owner decision %q %v", result, err)
			}
			return nil
		}
		return errors.New("no management tool")
	}
	binding, ok, err := f.svc.ResolveProjectContext(ctx, f.rootID, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("no binding %v", err)
	}
	msg, err := nextProjectDialogMessage(ctx, f.store, binding)
	must(t, err, "event message")
	must(t, f.rs.dispatchProjectDialog(ctx, f.store, binding, msg), "dispatch owner")
	got, err := f.svc.ResolveWorkerResource(ctx, src, op)
	if err != nil || got.State != "allowed" {
		t.Fatalf("owner response %+v %v", got, err)
	}
	return f, src, op
}

func TestWorkerResourceOwnerDecision(t *testing.T) {
	for _, change := range []string{"generation", "stop", "account", "binding", "approval", "revoke", "unknown"} {
		t.Run(change, func(t *testing.T) {
			f, x, op := newWorkerResourceFixture(t, false)
			ctx := t.Context()
			switch change {
			case "generation":
				_, err := f.store.db.Exec("UPDATE runflow_nodes SET execution_gen=execution_gen+1")
				must(t, err, "%s", change)
			case "stop":
				_, err := f.store.db.Exec("UPDATE stop_scope_workers SET state='revoked'")
				must(t, err, "%s", change)
			case "account":
				x.UserID = "another"
			case "binding":
				f.svc.SetWorkerResourceResolver(nil)
			case "approval":
				_, err := f.store.db.Exec("UPDATE pending_asks SET status='cancelled' WHERE id=?", x.ApprovalID)
				must(t, err, "%s", change)
			case "revoke":
				revokeWorkerResource(t, f, x, op)
			case "unknown":
				value := "updated"
				op.Action, op.OperationID, op.Content = "write", "same", &value
				calls := 0
				for range 2 {
					err := f.svc.PublishWorkerResource(ctx, x, op, func() error { calls++; return errors.New("interrupted") })
					if err == nil {
						t.Fatal("false success")
					}
				}
				op.Action = "status"
				receipt, err := f.svc.ResolveWorkerResource(ctx, x, op)
				if calls != 1 || err != nil || receipt.State != "execution_unknown" {
					t.Fatalf("replay %d %+v %v", calls, receipt, err)
				}
				return
			}
			if v, err := f.svc.ResolveWorkerResource(ctx, x, op); err == nil && v.State == "allowed" {
				t.Fatalf("stale scope %+v", v)
			}
		})
	}
}

func revokeWorkerResource(t *testing.T, f *lcCloseoutFixture, x WorkerResourceSource, op types.WorkerResourceOperation) {
	t.Helper()
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_manage" {
				raw, _ := json.Marshal(map[string]any{"task": x.TaskID, "management": map[string]string{"op": "revoke_resource", "entry": "撤销", "request_id": op.RequestID}})
				_, err := tool.Handler(ctx, raw)
				return err
			}
		}
		return errors.New("missing management")
	}
	f.postAndServe(t, "revoke", "撤销资料访问")
}
