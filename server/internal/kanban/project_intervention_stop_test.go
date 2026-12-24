package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestLCDirectInterventionStopControlPath(t *testing.T) {
	ctx := context.Background()
	t.Run("node_turn_uses_existing_control_entry", func(t *testing.T) {
		store, svc, task, node, _, root := lcInterventionHarness(t, "task-stop", "run-stop")
		canceller := &lcRecordingCanceller{}
		svc.WorkflowNodeCancellerPort = canceller
		pi := store.ProjectInterventions()
		in := DirectInterventionInput{
			InterventionID: "di-stop-node", RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a",
			RunflowID: node.RunID, RunflowNodeID: node.ID, NodeID: node.NodeID,
			UserID: "acct-1", Source: DirectInterventionSourceHTTP,
			Kind: DirectInterventionKindStop, BindingVersion: node.BindingVersion,
			ExecutionGen: node.ExecutionGen, Body: "立即停止当前回合",
		}
		rec, created, err := svc.StopDirectIntervention(ctx, in)
		if err != nil || !created || rec.BindingVersion != node.BindingVersion ||
			rec.ExecutionGen != node.ExecutionGen || rec.ControlState != DirectInterventionControlApplied {
			t.Fatalf("StopDirectIntervention = %+v created=%v err=%v", rec, created, err)
		}
		if canceller.count() != 1 {
			t.Fatalf("canceller calls = %d, want 1", canceller.count())
		}
		if decision, err := pi.CheckAction(ctx, DirectInterventionAction{
			RootID: root.ID, TaskID: task.ID, SessionKey: "sess-a", RunflowNodeID: node.ID,
		}); err != nil || decision.Allowed {
			t.Fatalf("stop did not leave local fence: %+v err=%v", decision, err)
		}
		// 同一干预重放不重复打断；明确停止只停当前回合，不取消节点行。
		replay, created, err := svc.StopDirectIntervention(ctx, in)
		if err != nil || created || replay.ControlState != DirectInterventionControlApplied {
			t.Fatalf("Stop replay = %+v created=%v err=%v", replay, created, err)
		}
		if canceller.count() != 1 {
			t.Fatalf("canceller calls after replay = %d, want 1", canceller.count())
		}
		after, err := store.RunflowNodeByID(ctx, node.ID)
		if err != nil || after.Status != RunflowNodeRunning {
			t.Fatalf("stop changed node row status: %+v err=%v", after, err)
		}
		events, err := svc.ListRouterEventsForTask(ctx, root.ID, task.ID)
		_ = events
		_ = err
	})

	t.Run("main_session_uses_turn_canceller_port", func(t *testing.T) {
		svc, root := newTestService(t, nil)
		store, err := svc.TaskStoreForRoot(root.ID)
		must(t, err, "TaskStoreForRoot")
		task := Task{ID: "task-stop-main", RootID: root.ID, Name: "主会话停止", Status: StatusPending, MainSessionKey: "sess-main"}
		if _, err := store.CreateTask(ctx, task, TaskEvent{ID: "ev-stop-main", TaskID: task.ID, Type: "created"}); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		var mu sync.Mutex
		calls := 0
		svc.SetSessionTurnCanceller(func(_ context.Context, rootID, sessionKey string) error {
			if rootID != root.ID || sessionKey != "sess-main" {
				t.Errorf("turn canceller args root=%s session=%s", rootID, sessionKey)
			}
			mu.Lock()
			calls++
			mu.Unlock()
			return nil
		})
		target, managed, err := svc.ResolveDirectInterventionTarget(ctx, root.ID, "sess-main")
		if err != nil || !managed || target.TaskID != task.ID || target.RunflowNodeID != "" {
			t.Fatalf("main target = %+v managed=%v err=%v", target, managed, err)
		}
		in := DirectInterventionInput{
			InterventionID: "di-stop-main", RootID: root.ID, TaskID: task.ID, SessionKey: "sess-main",
			UserID: "acct-1", Source: DirectInterventionSourceWebSocket,
			Kind: DirectInterventionKindStop, Body: "停下来",
		}
		rec, created, err := svc.StopDirectIntervention(ctx, in)
		if err != nil || !created || rec.ControlState != DirectInterventionControlApplied {
			t.Fatalf("StopDirectIntervention main = %+v created=%v err=%v", rec, created, err)
		}
		if _, created, err := svc.StopDirectIntervention(ctx, in); err != nil || created {
			t.Fatalf("Stop replay main created=%v err=%v", created, err)
		}
		mu.Lock()
		got := calls
		mu.Unlock()
		if got != 1 {
			t.Fatalf("session turn canceller calls = %d, want 1", got)
		}

		// 控制路径失败时保留已落盘的 stop fence，重放可再走控制入口。
		failIn := in
		failIn.InterventionID = "di-stop-fail"
		svc.SetSessionTurnCanceller(func(context.Context, string, string) error {
			return errors.New("injected cancel failure")
		})
		failed, created, err := svc.StopDirectIntervention(ctx, failIn)
		if err == nil || !created || failed.ControlState == DirectInterventionControlApplied {
			t.Fatalf("failed stop = %+v created=%v err=%v", failed, created, err)
		}
		if _, err := store.ProjectInterventions().Get(ctx, failIn.InterventionID); err != nil {
			t.Fatalf("failed stop fence not persisted: %v", err)
		}
	})
}
