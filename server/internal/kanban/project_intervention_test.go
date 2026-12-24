package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// Project Router 3d: TestLCDirectIntervention 先红后绿。
func TestLCDirectIntervention(t *testing.T) {
	ctx := context.Background()
	t.Run("record_atomic_fence_and_consultation", func(t *testing.T) {
		store, svc, task, nodeA, nodeB, root := lcInterventionHarness(t, "task-di", "run-di")
		otherStore, otherSvc, otherTask, otherNode, _, otherRoot := lcInterventionHarness(t, "task-other", "run-other")
		_ = otherSvc

		target, managed, err := svc.ResolveDirectInterventionTarget(ctx, root.ID, "sess-a")
		if err != nil || !managed {
			t.Fatalf("ResolveDirectInterventionTarget = %+v managed=%v err=%v", target, managed, err)
		}
		if target.TaskID != task.ID || target.RunflowNodeID != nodeA.ID ||
			target.BindingVersion != nodeA.BindingVersion || target.ExecutionGen != nodeA.ExecutionGen {
			t.Fatalf("target = %+v, nodeA = %+v", target, nodeA)
		}
		if _, managed, err := svc.ResolveDirectInterventionTarget(ctx, root.ID, "sess-not-managed"); err != nil || managed {
			t.Fatalf("unmanaged lookup managed=%v err=%v", managed, err)
		}

		link := &lcInterventionLink{online: false}
		pi := NewProjectInterventionStore(store.db, link)
		pi.now = func() time.Time { return time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC) }
		const body = "只做登录页，不要动结算模块"
		in := DirectInterventionInput{
			InterventionID: "di-1", RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a",
			RunflowID: nodeA.RunID, RunflowNodeID: nodeA.ID, NodeID: nodeA.NodeID,
			UserID: "acct-1", Source: DirectInterventionSourceHTTP,
			Kind: DirectInterventionKindInstruction, BindingVersion: nodeA.BindingVersion,
			ExecutionGen: nodeA.ExecutionGen, Body: body,
		}
		rec, created, err := pi.Record(ctx, in)
		if err != nil || !created {
			t.Fatalf("Record = %+v created=%v err=%v", rec, created, err)
		}
		if rec.State != DirectInterventionStatePending || rec.InputVersion != 1 ||
			rec.BodyHash == "" || rec.BodyHash == body || strings.Contains(rec.BodyHash, body) {
			t.Fatalf("record = %+v", rec)
		}
		lcAssertNoBodyStored(t, store, body)
		refs, err := pi.ListRouterNotificationRefs(ctx, root.ID)
		if err != nil || len(refs) != 1 {
			t.Fatalf("refs = %+v err=%v", refs, err)
		}
		if refs[0].State != "pending" || refs[0].Attempts != 0 || refs[0].Notification.BodyHash != rec.BodyHash {
			t.Fatalf("pending ref = %+v", refs[0])
		}
		if refs[0].Notification.TaskID != task.ID || refs[0].Notification.UserID != "acct-1" ||
			refs[0].Notification.RunflowNodeID != nodeA.ID || refs[0].Notification.InputVersion != 1 {
			t.Fatalf("notification metadata = %+v", refs[0].Notification)
		}
		if strings.Contains(refs[0].NotificationJSON, body) {
			t.Fatal("router notification payload contains worker body")
		}

		decision, err := pi.CheckAction(ctx, DirectInterventionAction{
			RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a", RunflowID: nodeA.RunID, RunflowNodeID: nodeA.ID,
		})
		if err != nil || decision.Allowed || decision.BlockingInterventionID != "di-1" {
			t.Fatalf("same node decision = %+v err=%v, want blocked by di-1", decision, err)
		}
		for _, action := range []DirectInterventionAction{
			{RootID: root.ID, TaskID: task.ID, SessionKey: "sess-b", RunflowID: nodeB.RunID, RunflowNodeID: nodeB.ID},
			{RootID: otherRoot.ID, TaskID: otherTask.ID, SessionKey: "sess-a", RunflowNodeID: otherNode.ID},
		} {
			if got, err := pi.CheckAction(ctx, action); err != nil || !got.Allowed {
				t.Fatalf("unrelated action %+v = %+v err=%v, want allowed", action, got, err)
			}
		}
		if got, err := pi.CheckAction(ctx, DirectInterventionAction{RootID: root.ID, TaskID: task.ID}); err != nil || got.Allowed {
			t.Fatalf("task-level action = %+v err=%v, want conservatively blocked", got, err)
		}

		replay, created, err := pi.Record(ctx, in)
		if err != nil || created || replay.InputVersion != rec.InputVersion || replay.BodyHash != rec.BodyHash {
			t.Fatalf("replay = %+v created=%v err=%v", replay, created, err)
		}
		changed := in
		changed.Body = "换一条要求"
		if _, _, err := pi.Record(ctx, changed); !errors.Is(err, ErrDirectInterventionConflict) {
			t.Fatalf("same id different body err = %v, want conflict", err)
		}

		lcExec(t, ctx, store, `CREATE TRIGGER lc_fail_intervention_ref BEFORE INSERT ON project_intervention_router_refs
BEGIN SELECT RAISE(ABORT, 'injected ref failure'); END;`)
		failed := in
		failed.InterventionID = "di-atomic-fail"
		if _, _, err := pi.Record(ctx, failed); err == nil {
			t.Fatal("Record with failing router ref insert succeeded, want rollback error")
		}
		lcExec(t, ctx, store, `DROP TRIGGER lc_fail_intervention_ref`)
		if _, err := pi.Get(ctx, failed.InterventionID); !errors.Is(err, ErrDirectInterventionNotFound) {
			t.Fatalf("failed intervention leaked: err=%v", err)
		}
		refs, err = pi.ListRouterNotificationRefs(ctx, root.ID)
		if err != nil || len(refs) != 1 || refs[0].Notification.InterventionID != "di-1" {
			t.Fatalf("refs after rollback = %+v err=%v", refs, err)
		}

		flush, err := pi.FlushRouterNotifications(ctx, root.ID)
		if !errors.Is(err, ErrDirectInterventionUnavailable) || flush.Pending != 1 || flush.Delivered != 0 {
			t.Fatalf("offline flush = %+v err=%v", flush, err)
		}
		if link.deliverCount() != 0 {
			t.Fatalf("offline link calls = %d, want 0", link.deliverCount())
		}
		refs, _ = pi.ListRouterNotificationRefs(ctx, root.ID)
		if refs[0].State != "pending" || refs[0].Attempts != 0 {
			t.Fatalf("offline ref mutated = %+v", refs[0])
		}
		if got, _ := pi.CheckAction(ctx, DirectInterventionAction{
			RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a", RunflowNodeID: nodeA.ID,
		}); got.Allowed {
			t.Fatal("offline pending fence stopped blocking old action")
		}
		link.setOnline(true)
		flush, err = pi.FlushRouterNotifications(ctx, root.ID)
		if err != nil || flush.Delivered != 1 || flush.Pending != 0 {
			t.Fatalf("online flush = %+v err=%v", flush, err)
		}
		if link.deliverCount() != 1 || link.applyCount("di-1") != 1 {
			t.Fatalf("online flush calls=%d applied=%d, want 1/1", link.deliverCount(), link.applyCount("di-1"))
		}
		refs, _ = pi.ListRouterNotificationRefs(ctx, root.ID)
		if refs[0].State != "delivered" || refs[0].Attempts != 1 || refs[0].DeliveredAt.IsZero() {
			t.Fatalf("delivered ref = %+v", refs[0])
		}
		flush, err = pi.FlushRouterNotifications(ctx, root.ID)
		if err != nil || flush.Delivered != 0 || link.deliverCount() != 1 {
			t.Fatalf("repeat flush = %+v err=%v calls=%d", flush, err, link.deliverCount())
		}

		if judged, err := pi.MarkJudged(ctx, "di-1"); err != nil || judged.State != DirectInterventionStateJudged {
			t.Fatalf("MarkJudged = %+v err=%v", judged, err)
		}
		if got, _ := pi.CheckAction(ctx, DirectInterventionAction{
			RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a", RunflowNodeID: nodeA.ID,
		}); !got.Allowed {
			t.Fatalf("action still blocked after judge: %+v", got)
		}

		otherPI := NewProjectInterventionStore(otherStore.db, nil)
		consult, created, err := otherPI.Record(ctx, DirectInterventionInput{
			InterventionID: "di-consult", RootID: otherRoot.ID, TaskID: otherTask.ID, SessionKey: "sess-a",
			RunflowID: otherNode.RunID, RunflowNodeID: otherNode.ID, NodeID: otherNode.NodeID,
			UserID: "acct-1", Source: DirectInterventionSourceHTTP,
			Kind: DirectInterventionKindConsultation, BindingVersion: otherNode.BindingVersion,
			ExecutionGen: otherNode.ExecutionGen, Body: "现在跑到哪一步了？",
		})
		if err != nil || !created || consult.State != DirectInterventionStateObserved {
			t.Fatalf("consultation = %+v created=%v err=%v", consult, created, err)
		}
		if got, err := otherPI.CheckAction(ctx, DirectInterventionAction{
			RootID: otherRoot.ID, TaskID: otherTask.ID, SessionKey: "sess-a", RunflowNodeID: otherNode.ID,
		}); err != nil || !got.Allowed {
			t.Fatalf("consultation blocked action: %+v err=%v", got, err)
		}
		afterTask, err := otherStore.GetTask(ctx, otherTask.ID)
		if err != nil || afterTask.Status != otherTask.Status || afterTask.MainSessionKey != otherTask.MainSessionKey {
			t.Fatalf("consultation changed task delegation: before=%+v after=%+v err=%v", otherTask, afterTask, err)
		}
		afterNode, err := otherStore.RunflowNodeByID(ctx, otherNode.ID)
		if err != nil || afterNode.BindingVersion != otherNode.BindingVersion ||
			afterNode.ExecutionGen != otherNode.ExecutionGen || afterNode.SessionKey != otherNode.SessionKey {
			t.Fatalf("consultation changed node delegation: before=%+v after=%+v err=%v", otherNode, afterNode, err)
		}
	})

	t.Run("receipt_loss_and_idempotent_receiver", func(t *testing.T) {
		ctx := context.Background()
		store, _, task, node, _, root := lcInterventionHarness(t, "task-lost", "run-lost")
		link := &lcInterventionLink{online: true, dropReceipt: true}
		pi := NewProjectInterventionStore(store.db, link)
		_, created, err := pi.Record(ctx, DirectInterventionInput{
			InterventionID: "di-lost", RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a",
			RunflowID: node.RunID, RunflowNodeID: node.ID, NodeID: node.NodeID,
			UserID: "acct-1", Source: DirectInterventionSourceWebSocket,
			Kind: DirectInterventionKindInstruction, BindingVersion: node.BindingVersion,
			ExecutionGen: node.ExecutionGen, Body: "离线前已经落下，回执丢了",
		})
		if err != nil || !created {
			t.Fatalf("Record created=%v err=%v", created, err)
		}
		flush, err := pi.FlushRouterNotifications(ctx, root.ID)
		if err == nil || flush.Pending != 1 {
			t.Fatalf("lost receipt flush = %+v err=%v", flush, err)
		}
		if link.deliverCount() != 1 || link.applyCount("di-lost") != 1 {
			t.Fatalf("lost receipt calls=%d applied=%d", link.deliverCount(), link.applyCount("di-lost"))
		}
		refs, _ := pi.ListRouterNotificationRefs(ctx, root.ID)
		if refs[0].State != "pending" || refs[0].Attempts != 1 {
			t.Fatalf("ref after lost receipt = %+v", refs[0])
		}
		flush, err = pi.FlushRouterNotifications(ctx, root.ID)
		if err != nil || flush.Delivered != 1 {
			t.Fatalf("retry flush = %+v err=%v", flush, err)
		}
		if link.deliverCount() != 2 || link.applyCount("di-lost") != 1 {
			t.Fatalf("retry calls=%d applied=%d, want 2/1", link.deliverCount(), link.applyCount("di-lost"))
		}
		flush, err = pi.FlushRouterNotifications(ctx, root.ID)
		if err != nil || flush.Delivered != 0 || link.deliverCount() != 2 {
			t.Fatalf("post-delivery flush = %+v err=%v calls=%d", flush, err, link.deliverCount())
		}
	})

	t.Run("receipt_lookup_avoids_retransmit", func(t *testing.T) {
		ctx := context.Background()
		store, _, task, node, _, root := lcInterventionHarness(t, "task-lookup", "run-lookup")
		link := &lcInterventionLink{online: true, dropReceipt: true, lookupEnabled: true}
		pi := NewProjectInterventionStore(store.db, link)
		if _, _, err := pi.Record(ctx, DirectInterventionInput{
			InterventionID: "di-lookup", RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a",
			RunflowID: node.RunID, RunflowNodeID: node.ID, NodeID: node.NodeID,
			UserID: "acct-1", Source: DirectInterventionSourceHTTP,
			Kind: DirectInterventionKindInstruction, BindingVersion: node.BindingVersion,
			ExecutionGen: node.ExecutionGen, Body: "查收据",
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		if _, err := pi.FlushRouterNotifications(ctx, root.ID); err == nil {
			t.Fatal("first flush with lost receipt succeeded, want error")
		}
		link.setDropReceipt(false)
		flush, err := pi.FlushRouterNotifications(ctx, root.ID)
		if err != nil || flush.Delivered != 1 {
			t.Fatalf("lookup flush = %+v err=%v", flush, err)
		}
		if link.deliverCount() != 1 || link.lookupCount() != 1 {
			t.Fatalf("lookup flush calls=%d lookups=%d, want 1/1", link.deliverCount(), link.lookupCount())
		}
	})
}

func lcInterventionHarness(t *testing.T, taskID, runID string) (*TaskStore, *Service, Task, RunflowNode, RunflowNode, fs.RootInfo) {
	t.Helper()
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, taskID, runID, agentGraph("node-1", "node-2"))
	nodeA := startWorkflowAgentNode(t, store, run.ID, "node-1", "sess-a")
	nodeB := startWorkflowAgentNode(t, store, run.ID, "node-2", "sess-b")
	task, err := store.GetTask(ctx, taskID)
	must(t, err, "GetTask")
	return store, svc, task, nodeA, nodeB, root
}

func lcAssertNoBodyStored(t *testing.T, store *TaskStore, body string) {
	t.Helper()
	tables := []string{"project_direct_interventions", "project_intervention_router_refs", "project_intervention_input_versions"}
	for _, table := range tables {
		rows, err := store.db.Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatalf("select %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for _, col := range cols {
			switch strings.ToLower(col) {
			case "body", "content", "message":
				t.Fatalf("table %s stores plaintext in column %s", table, col)
			}
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				if b, ok := v.([]byte); ok {
					v = string(b)
				}
				if strings.Contains(fmt.Sprint(v), body) {
					t.Fatalf("table %s contains plaintext body", table)
				}
			}
		}
		rows.Close()
	}
}

type lcInterventionLink struct {
	mu            sync.Mutex
	online        bool
	dropReceipt   bool
	lookupEnabled bool
	calls         []DirectInterventionNotification
	applied       map[string]int
	lookups       int
}

func (l *lcInterventionLink) setOnline(v bool) {
	l.mu.Lock()
	l.online = v
	l.mu.Unlock()
}

func (l *lcInterventionLink) setDropReceipt(v bool) {
	l.mu.Lock()
	l.dropReceipt = v
	l.mu.Unlock()
}

func (l *lcInterventionLink) ProjectInterventionLinkAvailable() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.online
}

func (l *lcInterventionLink) DeliverProjectIntervention(_ context.Context, n DirectInterventionNotification) (DirectInterventionReceipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, n)
	if l.applied == nil {
		l.applied = map[string]int{}
	}
	if l.applied[n.NotificationID] == 0 {
		l.applied[n.NotificationID] = 1
	}
	receipt := DirectInterventionReceipt{
		NotificationID: n.NotificationID, InterventionID: n.InterventionID,
		BodyHash: n.BodyHash, AppliedAt: time.Date(2026, 12, 24, 8, 1, 0, 0, time.UTC),
	}
	if l.dropReceipt {
		l.dropReceipt = false
		return DirectInterventionReceipt{}, errors.New("receipt lost after receiver applied")
	}
	return receipt, nil
}

func (l *lcInterventionLink) LookupProjectInterventionReceipt(_ context.Context, notificationID string) (DirectInterventionReceipt, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lookups++
	if !l.lookupEnabled {
		return DirectInterventionReceipt{}, false, nil
	}
	for _, n := range l.calls {
		if n.NotificationID == notificationID && l.applied[notificationID] > 0 {
			return DirectInterventionReceipt{
				NotificationID: n.NotificationID, InterventionID: n.InterventionID,
				BodyHash: n.BodyHash, AppliedAt: time.Date(2026, 12, 24, 8, 1, 0, 0, time.UTC),
			}, true, nil
		}
	}
	return DirectInterventionReceipt{}, false, nil
}

func (l *lcInterventionLink) deliverCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

func (l *lcInterventionLink) applyCount(interventionID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.applied["notif:"+interventionID] + l.applied[interventionID]
}

func (l *lcInterventionLink) lookupCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lookups
}
