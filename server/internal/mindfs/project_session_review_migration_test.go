package mindfs

import (
	"errors"
	"testing"

	projectref "mindfs/server/internal/controlsync/projectref"
)

func TestProjectSessionReviewRemoteRouteIsImmutableAndReadable(t *testing.T) {
	ctx := t.Context()
	svc, root, origin, main := newProjectSessionReviewTestService(t)
	route := &ProjectSessionReviewRemoteRoute{
		OriginRef: origin,
		TargetRef: projectref.ProjectRef{ProjectID: origin.ProjectID, NodeID: "node-b", RootID: "root-b", RootInstance: "instance-b", Revision: 4},
		OwnerID:   main.OwnerID, MainSessionKey: main.SessionKey,
		MessageType: "user", OriginalDialogMessageID: "dialog-original", InboxRequestID: "dialog:inbox-original",
	}
	req := ProjectSessionReviewRequest{RequestID: "psr:remote-route", AccountID: "account-1", NodeID: origin.NodeID,
		RootID: root, ProjectID: origin.ProjectID, SessionKey: "worker-session", ProjectRootInstance: origin.RootInstance,
		ProjectRevision: origin.Revision, ProjectOwnerID: main.OwnerID, ProjectMainSessionKey: main.SessionKey,
		TaskID: "task-remote", WorkerRunID: "run-remote", WorkerNodeID: "worker-node-row", ExecutionGen: 2,
		BindingVersion: 7, Input: "review this", RemoteRoute: route}
	row, created, err := svc.RegisterProjectSessionReview(ctx, req)
	if err != nil || !created || row.RemoteRoute == nil || *row.RemoteRoute != *route {
		t.Fatalf("register remote route: row=%+v created=%v err=%v", row, created, err)
	}
	got, err := svc.GetProjectSessionReview(ctx, root, req.RequestID)
	if err != nil || got.RemoteRoute == nil || *got.RemoteRoute != *route {
		t.Fatalf("read remote route: row=%+v err=%v", got, err)
	}
	changed := *route
	changed.InboxRequestID = "different-original"
	req.RemoteRoute = &changed
	if _, _, err := svc.RegisterProjectSessionReview(ctx, req); !errors.Is(err, ErrProjectSessionReviewConflict) {
		t.Fatalf("expected immutable route conflict, got %v", err)
	}
}

func TestProjectSessionReviewRemoteProofAcceptsEarlyReply(t *testing.T) {
	ctx := t.Context()
	a, rootA, origin, main := newProjectSessionReviewTestService(t)
	b, rootB, _, _ := newProjectSessionReviewTestService(t)
	original, _, err := a.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: rootA, Ref: origin,
		ContextKey: ProjectMainContextKey, OwnerID: main.OwnerID, Body: "review the active worker", Origin: ProjectDialogOriginUser,
		Source: "workspace", Timeline: "project-main"})
	if err != nil {
		t.Fatalf("store original message: %v", err)
	}
	storeA, err := a.taskStore(rootA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = storeA.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(original.ID)); err != nil {
		t.Fatalf("load original inbox receipt: %v", err)
	}
	target := projectref.ProjectRef{ProjectID: origin.ProjectID, NodeID: "node-b", RootID: rootB,
		RootInstance: "instance-b", Revision: 4}
	route := &ProjectSessionReviewRemoteRoute{OriginRef: origin, TargetRef: target,
		OwnerID: main.OwnerID, MainSessionKey: main.SessionKey, MessageType: "user",
		OriginalDialogMessageID: original.ID, InboxRequestID: projectDialogInboxRequestID(original.ID)}
	base := ProjectSessionReviewRequest{RequestID: "psr:remote-early", AccountID: "account-1", ProjectID: origin.ProjectID,
		SessionKey: "worker-session", TaskID: "task-remote", WorkerRunID: "run-remote",
		WorkerNodeID: "runflow-node-row", ExecutionGen: 3, BindingVersion: 8, Input: "review this", RemoteRoute: route}
	source := base
	source.NodeID, source.RootID, source.ProjectRootInstance, source.ProjectRevision = origin.NodeID, rootA, origin.RootInstance, origin.Revision
	source.ProjectOwnerID, source.ProjectMainSessionKey = main.OwnerID, main.SessionKey
	if _, _, err := a.RegisterProjectSessionReview(ctx, source); err != nil {
		t.Fatalf("register source row: %v", err)
	}
	targetReq := base
	targetReq.NodeID, targetReq.RootID = target.NodeID, rootB
	targetReq.ProjectRootInstance, targetReq.ProjectRevision = target.RootInstance, target.Revision
	if _, _, err := b.RegisterProjectSessionReview(ctx, targetReq); err != nil {
		t.Fatalf("register target row without a local main context: %v", err)
	}
	if _, claimed, err := a.ClaimProjectSessionReviewDelivery(ctx, rootA, base.RequestID); err != nil || !claimed {
		t.Fatalf("claim source row: claimed=%v err=%v", claimed, err)
	}
	if _, claimed, err := b.ClaimProjectSessionReviewDelivery(ctx, rootB, base.RequestID); err != nil || !claimed {
		t.Fatalf("claim target row: claimed=%v err=%v", claimed, err)
	}
	targetRow, err := b.SettleProjectSessionReviewDelivery(ctx, rootB, base.RequestID, "submitted", "")
	if err != nil {
		t.Fatalf("settle target row: %v", err)
	}
	reply := ProjectSessionReviewReply{RequestID: base.RequestID, AccountID: base.AccountID, NodeID: target.NodeID,
		SessionKey: base.SessionKey, TaskID: base.TaskID, Body: "reviewed"}
	lane := projectDialogLane{rootA, origin.ProjectID, ProjectMainContextKey}
	wakes := make(chan struct{}, 4)
	a.mu.Lock()
	if a.dialogWake == nil {
		a.dialogWake = make(map[projectDialogLane]chan struct{})
	}
	a.dialogWake[lane] = wakes
	a.mu.Unlock()
	if err := a.CheckProjectReviewOrigin(ctx, route, base.RequestID); err != nil {
		t.Fatal(err)
	}
	if _, err := storeA.db.ExecContext(ctx, `UPDATE project_owners SET owner_id='moved' WHERE project_id=?`, origin.ProjectID); err != nil {
		t.Fatal(err)
	}
	if err := a.CheckProjectReviewOrigin(ctx, route, base.RequestID); err == nil {
		t.Fatal("sent after ownership changed")
	}
	if _, _, err := a.RecordRemoteProjectSessionReviewReply(ctx, rootA, reply, ProjectSessionReviewDeliveryProofFromRow(targetRow)); err == nil || len(wakes) != 0 {
		t.Fatal("accepted stale owner")
	}
	if _, err := storeA.db.ExecContext(ctx, `UPDATE project_owners SET owner_id=? WHERE project_id=?`, main.OwnerID, origin.ProjectID); err != nil {
		t.Fatal(err)
	}
	row, created, err := a.RecordRemoteProjectSessionReviewReply(ctx, rootA, reply, ProjectSessionReviewDeliveryProofFromRow(targetRow))
	if err != nil || !created || row.DeliveryState != "submitted" || row.RepliedAt == "" {
		t.Fatalf("record early remote reply: row=%+v created=%v err=%v", row, created, err)
	}
	if _, created, err := a.RecordRemoteProjectSessionReviewReply(ctx, rootA, reply, ProjectSessionReviewDeliveryProofFromRow(targetRow)); err != nil || created || len(wakes) != 1 {
		t.Fatalf("duplicate reply created=%v wakes=%d err=%v", created, len(wakes), err)
	}
	badProof := ProjectSessionReviewDeliveryProofFromRow(targetRow)
	badProof.BindingVersion++
	if _, _, err := a.RecordRemoteProjectSessionReviewReply(ctx, rootA, reply, badProof); !errors.Is(err, ErrProjectSessionReviewOriginMismatch) {
		t.Fatalf("expected mismatched remote proof rejection, got %v", err)
	}
	binding, ok, err := a.ResolveProjectContext(ctx, rootA, origin.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("load source main context: ok=%v err=%v", ok, err)
	}
	if _, _, err := a.PostProjectSessionReviewReplyEvent(ctx, binding, reply,
		projectSessionReviewEnvelope(row, reply.Body), row); !errors.Is(err, ErrProjectSessionReviewOriginMismatch) {
		t.Fatalf("expected exported event API to reject remote row without proof, got %v", err)
	}
	if _, created, err := a.RecordProjectSessionReviewReply(ctx, rootA, reply); err == nil || created {
		t.Fatal("ordinary reply path accepted a remote route row")
	}
	if _, err := storeA.db.ExecContext(ctx, `UPDATE project_session_reviews SET wake_message_id='different' WHERE request_id=?`, base.RequestID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.RecordRemoteProjectSessionReviewReply(ctx, rootA, reply, ProjectSessionReviewDeliveryProofFromRow(targetRow)); err == nil || len(wakes) != 1 {
		t.Fatal("replay accepted broken wake linkage")
	}

}

// Pre-binding rows must remain visible but cannot inherit a new owner's inbox.
func TestProjectSessionReviewLegacyLedger(t *testing.T) {
	ctx := t.Context()
	svc, root, ref, _ := newProjectSessionReviewTestService(t)
	store, err := svc.taskStore(root)
	must(t, err, "store")
	_, err = store.db.ExecContext(ctx, `CREATE TABLE project_session_reviews (
 request_id TEXT PRIMARY KEY, account_id TEXT NOT NULL, node_id TEXT NOT NULL,
 root_id TEXT NOT NULL, project_id TEXT NOT NULL, session_key TEXT NOT NULL,
 input_hash TEXT NOT NULL, delivery_state TEXT NOT NULL DEFAULT '',
 attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
 registered_at TEXT NOT NULL, delivered_at TEXT NOT NULL DEFAULT '',
 replied_at TEXT NOT NULL DEFAULT '', reply_hash TEXT NOT NULL DEFAULT '',
 reply_session TEXT NOT NULL DEFAULT '', wake_message_id TEXT NOT NULL DEFAULT '',
 updated_at TEXT NOT NULL)`)
	must(t, err, "legacy schema")
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_session_reviews(request_id,account_id,node_id,root_id,project_id,session_key,input_hash,delivery_state,registered_at,updated_at)
 VALUES('psr:legacy','account-1',?,?,?,'session-1','old','delivered','then','then')`, ref.NodeID, root, ref.ProjectID)
	must(t, err, "legacy receipt")
	for range 2 {
		st, err := svc.ProjectSessionReviewStatus(ctx, root, "psr:legacy")
		if err != nil || st.State != "delivered" || st.ReplyReceived {
			t.Fatalf("legacy status %+v %v", st, err)
		}
	}
	reply := ProjectSessionReviewReply{RequestID: "psr:legacy", AccountID: "account-1", NodeID: ref.NodeID, SessionKey: "session-1", Body: "late"}
	if _, created, err := svc.RecordProjectSessionReviewReply(ctx, root, reply); err == nil || created {
		t.Fatal("accepted an unbound legacy reply")
	}
	row := registerReviewRequest(t, svc, ctx, root, ref, "psr:current")
	if row.ProjectOwnerID == "" || row.ProjectMainSessionKey == "" {
		t.Fatal("new review lost main binding")
	}
}

func TestProjectSessionReviewStopAfterDelivery(t *testing.T) {
	ctx := t.Context()
	svc, root, ref, _ := newProjectSessionReviewTestService(t)
	row := registerReviewRequest(t, svc, ctx, root, ref, "psr:halt")
	_, err := svc.SettleProjectSessionReviewDelivery(ctx, root, row.RequestID, "delivered", "")
	must(t, err, "delivered")
	store, err := svc.taskStore(root)
	must(t, err, "store")
	_, err = NewProjectOwnership(store, ref.NodeID, nil).RequestProjectStop(ctx, ref, ProjectStopRequest{ActionID: row.RequestID, RequestID: "stop-one", TargetNodeID: ref.NodeID, TargetRootID: root, Reachable: true})
	must(t, err, "stop")
	reply := ProjectSessionReviewReply{RequestID: row.RequestID, AccountID: row.AccountID, NodeID: ref.NodeID, SessionKey: row.SessionKey, Body: "late"}
	if _, created, err := svc.RecordProjectSessionReviewReply(ctx, root, reply); err == nil || created {
		t.Fatal("stopped review woke project")
	}
}
