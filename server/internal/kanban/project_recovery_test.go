package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// lcResponsibilityRuntime 用真实 3a outbox/inbox 与确定性任务事件承载恢复
// 流水线的四个环节，所有副作用都落在临时数据库里，重开后按实际行数核对。
type lcRecoveryRuntime struct {
	sender        *TaskStore
	receiver      *TaskStore
	link          *lcMessageLink
	writeCalls    int
	deliverCalls  int
	actCalls      int
	writeFailOnce bool
}

func (r *lcRecoveryRuntime) Write(ctx context.Context, rec ProjectResponsibilityRecord) error {
	r.writeCalls++
	if r.writeFailOnce {
		r.writeFailOnce = false
		return errors.New("injected write failure")
	}
	_, _, err := r.sender.ProjectDelivery(r.link).Submit(ctx, ProjectInboxRequest{
		RequestID: rec.ActionID,
		Scope: ProjectInboxScope{
			RootID: rec.RootID, ProjectID: rec.ProjectID,
			SessionKey: rec.SessionKey, TaskID: rec.TaskID,
		},
		Body: rec.Body, PayloadJSON: rec.PayloadJSON,
	})
	return err
}

func (r *lcRecoveryRuntime) Written(ctx context.Context, rec ProjectResponsibilityRecord) (bool, error) {
	_, err := r.sender.ProjectDelivery(r.link).GetRecord(ctx, rec.ActionID)
	if errors.Is(err, ErrProjectInboxNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (r *lcRecoveryRuntime) Deliver(ctx context.Context, rec ProjectResponsibilityRecord) error {
	r.deliverCalls++
	_, err := r.sender.ProjectDelivery(r.link).Deliver(ctx, rec.ActionID)
	return err
}

func (r *lcRecoveryRuntime) Delivered(ctx context.Context, rec ProjectResponsibilityRecord) (bool, error) {
	record, err := r.sender.ProjectDelivery(r.link).GetRecord(ctx, rec.ActionID)
	if errors.Is(err, ErrProjectInboxNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return record.State == ProjectDeliveryDelivered, nil
}

func (r *lcRecoveryRuntime) Act(ctx context.Context, rec ProjectResponsibilityRecord) error {
	r.actCalls++
	payload, err := json.Marshal(map[string]any{"action_id": rec.ActionID, "action_no": rec.ActionNo})
	if err != nil {
		return err
	}
	_, err = r.receiver.AddEventOnce(ctx, TaskEvent{
		ID: "responsibility-action:" + rec.ActionID, TaskID: rec.TaskID,
		Type: "project_responsibility_action", Payload: string(payload), CreatedAt: time.Now().UTC(),
	})
	return err
}

func (r *lcRecoveryRuntime) Acted(ctx context.Context, rec ProjectResponsibilityRecord) (bool, error) {
	var count int
	err := r.receiver.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM task_events WHERE id = ?`, "responsibility-action:"+rec.ActionID).Scan(&count)
	return count > 0, err
}

func lcOpenRecoveryPair(t *testing.T, dir string) (*TaskStore, *TaskStore, fs.RootInfo, fs.RootInfo) {
	t.Helper()
	senderRoot := fs.NewRootInfo("sender", "sender", dir+"/sender")
	receiverRoot := fs.NewRootInfo("receiver", "receiver", dir+"/receiver")
	sender := lcOpenOwnershipStore(t, dir+"/db-sender", senderRoot)
	receiver := lcOpenOwnershipStore(t, dir+"/db-receiver", receiverRoot)
	return sender, receiver, senderRoot, receiverRoot
}

func lcReopenRecoveryPair(t *testing.T, sender, receiver *TaskStore, dir string,
	senderRoot, receiverRoot fs.RootInfo) (*TaskStore, *TaskStore) {
	t.Helper()
	if err := sender.Close(); err != nil {
		t.Fatalf("close sender: %v", err)
	}
	if err := receiver.Close(); err != nil {
		t.Fatalf("close receiver: %v", err)
	}
	return lcOpenOwnershipStore(t, dir+"/db-sender", senderRoot),
		lcOpenOwnershipStore(t, dir+"/db-receiver", receiverRoot)
}

func lcTableCount(t *testing.T, store *TaskStore, query string, args ...any) int {
	t.Helper()
	var n int
	if err := store.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

func lcResponsibilityCrashRecovery(t *testing.T) {
	ctx := context.Background()
	crashPoints := []ProjectResponsibilityCrashPoint{
		ProjectCrashAfterWrite, ProjectCrashAfterClaim,
		ProjectCrashAfterDeliver, ProjectCrashAfterAction,
	}
	for _, crash := range crashPoints {
		t.Run(string(crash), func(t *testing.T) {
			dir := t.TempDir()
			sender, receiver, senderRoot, receiverRoot := lcOpenRecoveryPair(t, dir)
			link := &lcMessageLink{online: true, target: receiver, lookupEnabled: true}
			rt := &lcRecoveryRuntime{sender: sender, receiver: receiver, link: link}
			rec := ProjectResponsibilityRecord{
				ActionID: "act-crash-" + string(crash), ActionNo: 7,
				RootID: "root-gap", ProjectID: "proj-gap", SessionKey: "session-original",
				TaskID: "task-gap", RunID: "run-7", Body: "execute delegated action",
				PayloadJSON: `{"kind":"delegation","action_no":7}`,
				DueAt:       time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC),
			}
			_, err := sender.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{
				Claimer: "worker-1", CrashAfter: crash,
			})
			if !errors.Is(err, ErrProjectRecoveryCrash) {
				t.Fatalf("crash after %s: err=%v, want ErrProjectRecoveryCrash", crash, err)
			}
			if got := lcTableCount(t, sender, `SELECT COUNT(*) FROM project_delivery_outbox WHERE request_id=?`, rec.ActionID); got != 1 {
				t.Fatalf("outbox rows after %s = %d, want 1", crash, got)
			}
			wantInbox, wantAct := 0, 0
			switch crash {
			case ProjectCrashAfterDeliver:
				wantInbox = 1
			case ProjectCrashAfterAction:
				wantInbox, wantAct = 1, 1
			}
			if got := lcTableCount(t, receiver, `SELECT COUNT(*) FROM project_inbox_messages WHERE request_id=?`, rec.ActionID); got != wantInbox {
				t.Fatalf("inbox rows after %s = %d, want %d", crash, got, wantInbox)
			}
			if got := lcTableCount(t, receiver, `SELECT COUNT(*) FROM task_events WHERE id=?`, "responsibility-action:"+rec.ActionID); got != wantAct {
				t.Fatalf("action events after %s = %d, want %d", crash, got, wantAct)
			}

			// 模拟进程重启：关库重开，继续用原动作号/动作编号。
			sender, receiver = lcReopenRecoveryPair(t, sender, receiver, dir, senderRoot, receiverRoot)
			link.target = receiver
			rt.sender, rt.receiver = sender, receiver
			got, err := sender.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{Claimer: "worker-2"})
			if err != nil {
				t.Fatalf("recover after %s: %v", crash, err)
			}
			if got.ActionID != rec.ActionID || got.ActionNo != rec.ActionNo ||
				got.State != ProjectResponsibilityCompleted || got.CompletedAt.IsZero() {
				t.Fatalf("recovered record = %+v, want completed with original action id/no", got)
			}
			// 只补缺失环节：每个外部副作用恰好一次，重开不重复写入/送达/动作。
			if rt.writeCalls != 1 || rt.deliverCalls != 1 || rt.actCalls != 1 {
				t.Fatalf("runtime calls write=%d deliver=%d act=%d, want 1/1/1",
					rt.writeCalls, rt.deliverCalls, rt.actCalls)
			}
			if link.deliverCount() != 1 {
				t.Fatalf("link deliver calls = %d, want 1", link.deliverCount())
			}
			if n := lcTableCount(t, sender, `SELECT COUNT(*) FROM project_delivery_outbox WHERE request_id=?`, rec.ActionID); n != 1 {
				t.Fatalf("outbox rows after recovery = %d, want 1", n)
			}
			if n := lcTableCount(t, receiver, `SELECT COUNT(*) FROM project_inbox_messages WHERE request_id=?`, rec.ActionID); n != 1 {
				t.Fatalf("inbox rows after recovery = %d, want 1", n)
			}
			if n := lcTableCount(t, receiver, `SELECT COUNT(*) FROM task_events WHERE id=?`, "responsibility-action:"+rec.ActionID); n != 1 {
				t.Fatalf("action events after recovery = %d, want 1", n)
			}
			var payload string
			if err := receiver.db.QueryRow(`SELECT payload_json FROM task_events WHERE id=?`,
				"responsibility-action:"+rec.ActionID).Scan(&payload); err != nil {
				t.Fatalf("load action payload: %v", err)
			}
			if !strings.Contains(payload, `"action_no":7`) || !strings.Contains(payload, rec.ActionID) {
				t.Fatalf("action payload %q lost original action id/no", payload)
			}

			// 完成后再跑一次不得产生新副作用。
			if _, err := sender.ProjectRecovery().RunResponsibility(ctx, rec, rt, ProjectRecoveryOptions{Claimer: "worker-3"}); err != nil {
				t.Fatalf("idempotent rerun: %v", err)
			}
			if rt.writeCalls != 1 || rt.deliverCalls != 1 || rt.actCalls != 1 || link.deliverCount() != 1 {
				t.Fatalf("rerun repeated stages: write=%d deliver=%d act=%d link=%d",
					rt.writeCalls, rt.deliverCalls, rt.actCalls, link.deliverCount())
			}
		})
	}
}

func lcResponsibilityQuotaHold(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root := fs.NewRootInfo("root-hold", "root-hold", dir+"/root-hold")
	store := lcOpenOwnershipStore(t, dir+"/db-hold", root)
	if _, err := store.CreateTask(ctx, Task{ID: "task-hold", RootID: root.ID, Status: StatusRunning},
		TaskEvent{ID: "ev-hold", TaskID: "task-hold", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	run := &Runflow{
		ID: "run-hold", TaskID: "task-hold", Version: "wf:v1", Revision: 1,
		Graph: wfDef(wfNode("agent-1", NodeKindAgent)),
	}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	hold, err := store.RecordRunflowQuotaHold(ctx, run.ID, "nr-quota", "agent-1",
		"2026-12-24T12:00:00Z", supervisionMaxHoldsPerRun)
	if err != nil || !hold.Granted || hold.Used != 1 || hold.Already ||
		hold.NoticeID != quotaHoldNoticeID("nr-quota") {
		t.Fatalf("RecordRunflowQuotaHold = %+v err=%v", hold, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close hold store: %v", err)
	}
	reopened := lcOpenOwnershipStore(t, dir+"/db-hold", root)
	if got := loadHoldsUsed(t, reopened, run.ID); got != 1 {
		t.Fatalf("holds_used after crash = %d, want 1", got)
	}
	if notices := holdNotices(t, reopened, "task-hold"); len(notices) != 0 {
		t.Fatalf("notices before recovery = %d, want 0 (crash between hold count and notice)", len(notices))
	}
	ev, created, err := reopened.RecoverRunflowQuotaHoldNotice(ctx, "task-hold", "nr-quota")
	if err != nil || !created || ev.ID != hold.NoticeID || ev.Type != TaskEventQuotaHold {
		t.Fatalf("RecoverRunflowQuotaHoldNotice = %+v created=%v err=%v", ev, created, err)
	}
	if body := quotaHoldNoticeBodyOf(t, ev); !strings.Contains(body, "agent-1") || !strings.Contains(body, "1/3") {
		t.Fatalf("recovered notice body = %q", body)
	}
	if got := loadHoldsUsed(t, reopened, run.ID); got != 1 {
		t.Fatalf("holds_used after notice recovery = %d, want 1", got)
	}
	if again, createdAgain, err := reopened.RecoverRunflowQuotaHoldNotice(ctx, "task-hold", "nr-quota"); err != nil ||
		createdAgain || again.ID != ev.ID {
		t.Fatalf("repeat notice recovery = %+v created=%v err=%v, want same id no-op", again, createdAgain, err)
	}
	if notices := holdNotices(t, reopened, "task-hold"); len(notices) != 1 {
		t.Fatalf("notices after recovery = %d, want 1", len(notices))
	}
	againHold, err := reopened.RecordRunflowQuotaHold(ctx, run.ID, "nr-quota", "agent-1",
		"2026-12-24T12:00:00Z", supervisionMaxHoldsPerRun)
	if err != nil || !againHold.Granted || !againHold.Already || againHold.Used != 1 {
		t.Fatalf("replayed hold = %+v err=%v, want existing grant without increment", againHold, err)
	}
	if got := loadHoldsUsed(t, reopened, run.ID); got != 1 {
		t.Fatalf("holds_used after hold replay = %d, want 1", got)
	}
	if notices := holdNotices(t, reopened, "task-hold"); len(notices) != 1 {
		t.Fatalf("notices after hold replay = %d, want 1", len(notices))
	}
}

func lcResponsibilityCompensationPaths(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root := fs.NewRootInfo("root-gap", "root-gap", dir+"/root")
	store := lcOpenOwnershipStore(t, dir+"/db-comp", root)
	rs := NewRouterStore(store.db)
	failed, _, err := rs.InsertEvent(ctx, RouterEvent{
		RootID: root.ID, TaskID: "task-comp", RunID: "run-comp",
		Kind: RouterEventRunSettled, InstanceKey: "run-comp", TurnID: "turn-orig",
	})
	if err != nil {
		t.Fatalf("insert failed settle event: %v", err)
	}
	if ok, err := rs.ClaimEvent(ctx, failed.ID, "worker"); err != nil || !ok {
		t.Fatalf("claim failed event = %v/%v", ok, err)
	}
	if err := rs.CompleteEvent(ctx, failed.ID, RouterEventFailed, "context deadline exceeded"); err != nil {
		t.Fatalf("complete failed event: %v", err)
	}
	recovered, requeued, err := rs.RecoverFailedSettleEvent(ctx, failed.ID, "recover missing settlement")
	if err != nil || !requeued || recovered.ID != failed.ID || recovered.Status != RouterEventPending {
		t.Fatalf("RecoverFailedSettleEvent = %+v requeued=%v err=%v", recovered, requeued, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close comp store: %v", err)
	}
	store = lcOpenOwnershipStore(t, dir+"/db-comp", root)
	rs = NewRouterStore(store.db)
	if _, again, err := rs.RecoverFailedSettleEvent(ctx, failed.ID, "repeat"); err != nil || again {
		t.Fatalf("repeat recover = requeued=%v err=%v, want false/no-op", again, err)
	}
	events, err := rs.ListEventsByTask(ctx, "task-comp")
	if err != nil || len(events) != 1 || events[0].ID != failed.ID {
		t.Fatalf("compensated events = %+v err=%v, want single original event id", events, err)
	}

	// 预算延后：原事件号与回合号不变，到期后才重新进入待处理列表。
	deferred, _, err := rs.InsertEvent(ctx, RouterEvent{
		RootID: root.ID, TaskID: "task-budget", Kind: RouterEventTurnSettled,
		InstanceKey: "turn-budget", TurnID: "turn-budget",
	})
	if err != nil {
		t.Fatalf("insert budget event: %v", err)
	}
	if ok, err := rs.ClaimEvent(ctx, deferred.ID, "worker"); err != nil || !ok {
		t.Fatalf("claim budget event = %v/%v", ok, err)
	}
	if err := rs.deferSettlement(ctx, deferred.ID, "worker"); err != nil {
		t.Fatalf("deferSettlement: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close budget store: %v", err)
	}
	store = lcOpenOwnershipStore(t, dir+"/db-comp", root)
	rs = NewRouterStore(store.db)
	rows, err := rs.ListEventsByTask(ctx, "task-budget")
	if err != nil || len(rows) != 1 || rows[0].ID != deferred.ID || rows[0].TurnID != deferred.TurnID ||
		rows[0].Status != RouterEventPending || rows[0].LastError != settlementDeferred {
		t.Fatalf("deferred event = %+v err=%v, want pending with original id/turn", rows, err)
	}
	if pending, err := rs.ListPendingEvents(ctx, 50); err != nil || lcHasEvent(pending, deferred.ID) {
		t.Fatalf("not-yet-due deferred event polled: %+v err=%v", pending, err)
	}
	old := formatRouterTime(time.Now().UTC().Add(-2 * time.Minute))
	if _, err := store.db.ExecContext(ctx, `UPDATE router_events SET updated_at = ? WHERE id = ?`, old, deferred.ID); err != nil {
		t.Fatalf("backdate deferred event: %v", err)
	}
	pending, err := rs.ListPendingEvents(ctx, 50)
	if err != nil || !lcHasEvent(pending, deferred.ID) {
		t.Fatalf("due deferred event missing from pending list: %+v err=%v", pending, err)
	}
}

func lcHasEvent(events []RouterEvent, id string) bool {
	for _, ev := range events {
		if ev.ID == id {
			return true
		}
	}
	return false
}

func TestLCResponsibilityGapReplayIdentity(t *testing.T) {
	ctx := context.Background()
	store := lcOpenGapStore(t, t.TempDir())
	recovery := store.ProjectRecovery()
	rec := ProjectResponsibilityRecord{RootID: "root-gap", ActionID: "one", ProjectID: "p1", ActionNo: 1, TaskID: "task", SessionKey: "s", Body: "original", State: ProjectResponsibilityCompleted}
	_, err := recovery.RecordResponsibility(ctx, rec)
	must(t, err, "record")
	for _, mutate := range []func(*ProjectResponsibilityRecord){
		func(r *ProjectResponsibilityRecord) { r.ProjectID = "p2" },
		func(r *ProjectResponsibilityRecord) { r.Body = "different" },
		func(r *ProjectResponsibilityRecord) { r.SessionKey = "other" },
		func(r *ProjectResponsibilityRecord) { r.ActionNo = 0 },
	} {
		changed := rec
		mutate(&changed)
		if _, err := recovery.RecordResponsibility(ctx, changed); !errors.Is(err, ErrProjectRecoveryConflict) {
			t.Errorf("accepted changed registration: %v", err)
		}
		if _, err := recovery.RunResponsibility(ctx, changed, &lcRecoveryRuntime{}, ProjectRecoveryOptions{}); !errors.Is(err, ErrProjectRecoveryConflict) {
			t.Errorf("accepted changed recovery: %v", err)
		}
	}
}
