package mindfs

import "testing"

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
