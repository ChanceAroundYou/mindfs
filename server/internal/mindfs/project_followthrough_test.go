package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProjectScheduleFollowsSameRunOnly(t *testing.T) {
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	var approval string
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		turn, _ := ProjectContextTurnFromContext(ctx)
		run, err := f.store.RunflowByID(ctx, f.runID)
		if err != nil {
			return err
		}
		observe := func(key string, rev int) {
			turn.observeProjectRun(id, map[string]any{"run_state": "current", "run_id": key, "revision": rev})
		}
		rev := run.Revision
		observe(run.ID, rev)
		if err = f.store.SaveRunflow(ctx, run); err != nil {
			return err
		}
		if err = applyCloseoutDefaults(ctx, f.svc, f.store, "complete_task", &projectCloseoutArgs{TaskID: id}); !errors.Is(err, ErrProjectCutoverTargetMismatch) {
			return fmt.Errorf("stale write: %v", err)
		}
		for _, tool := range req.Tools {
			if tool.Name != "project_schedule_check" {
				continue
			}
			args := map[string]any{"task_id": id, "reason": "check next attempt", "at": time.Now().Add(time.Hour).Format(time.RFC3339)}
			for _, key := range []string{"other", ""} {
				observe(key, rev)
				if _, err := lcInvokeActionTool(ctx, tool, args); err == nil {
					return fmt.Errorf("unexpected retarget from %q", key)
				}
			}
			observe(run.ID, rev)
			for i := 0; i < 2; i++ {
				raw, _ := json.Marshal(args)
				reply, err := tool.Handler(ctx, raw)
				if err != nil {
					return err
				}
				var out struct {
					ID string `json:"approval_id"`
				}
				if json.Unmarshal([]byte(reply), &out) != nil || out.ID == "" || i > 0 && out.ID != approval {
					return fmt.Errorf("schedule: %s", reply)
				}
				approval = out.ID
			}
			return nil
		}
		return errors.New("no schedule tool")
	}
	f.postAndServe(t, "schedule-after-retry", "稍后检查这张卡")
	a, err := NewPendingAskStore(f.store.db).GetPendingAsk(t.Context(), approval)
	must(t, err, "schedule approval")
	f.approve(t, a)
	var n int
	must(t, f.store.db.QueryRow("SELECT count(*) FROM router_events WHERE kind='scheduled_check' AND task_id=? AND run_id=?", id, f.runID).Scan(&n), "scheduled")
	if n != 1 {
		t.Fatalf("got %d checks", n)
	}
}

func TestProjectProfileNoChangeReceipt(t *testing.T) {
	f := newLCCloseout(t)
	run, err := f.store.RunflowByID(t.Context(), f.runID)
	must(t, err, "run")
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET status='pending' WHERE id='node-closeout'")
	must(t, err, "pending node")
	setGraphNodeParam(&run.Graph, "build", "effort", "high")
	must(t, f.store.SaveRunflow(t.Context(), run), "graph")
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_control_run" {
				continue
			}
			c := map[string]any{"mode": "edit", "reason": "preset", "revision": run.Revision, "node_id": "build", "profile": map[string]string{"effort": " high "}}
			args := map[string]any{"task_id": run.TaskID, "run_id": run.ID, "control": c}
			r, err := lcInvokeActionTool(ctx, tool, args)
			if err != nil || r.State != "unchanged" || r.Started || r.Recorded || r.RunID != run.ID {
				return fmt.Errorf("no-op: %+v %v", r, err)
			}
			c["revision"] = run.Revision - 1
			if _, err = lcInvokeActionTool(ctx, tool, args); err == nil {
				return errors.New("stale edit accepted")
			}
			return nil
		}
		return errors.New("no control tool")
	}
	f.postAndServe(t, "same-profile", "核对配置")
	var n int
	must(t, f.store.db.QueryRow("SELECT count(*) FROM pending_asks WHERE action_kind='project.control_run'").Scan(&n), "asks")
	fresh, err := f.store.RunflowByID(t.Context(), f.runID)
	must(t, err, "fresh")
	if n != 0 || fresh.Revision != run.Revision {
		t.Fatal("no-op changed state")
	}
	low := "low"
	_, err = projectRunControlStamp(t.Context(), f.store, Task{}, fresh, &projectRunControl{Mode: "edit", NodeID: "build", Reason: "preset", Revision: fresh.Revision, Profile: &projectRunProfile{Effort: &low}}, "")
	must(t, err, "effort-only change")
}

func TestProjectUnknownControlVisible(t *testing.T) {
	f, a, _ := orphanedNodeControl(t)
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	var raw string
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_inspect" {
				arg, _ := json.Marshal(map[string]any{"task": a.TaskID, "view": "approvals"})
				var err error
				raw, err = tool.Handler(ctx, arg)
				return err
			}
		}
		return errors.New("no inspect tool")
	}
	f.postAndServe(t, "inspect-control", "核对控制记录")
	for _, field := range []string{a.ID, "action_id", "execution_claimed_at", "node-closeout", "interrupt", f.runID} {
		if !strings.Contains(raw, field) {
			t.Fatalf("missing %s: %s", field, raw)
		}
	}
	if strings.Contains(raw, "interrupt old worker") || strings.Contains(raw, a.ExecutionClaimToken) {
		t.Fatal("leaked payload")
	}

	_, err := f.store.db.Exec("UPDATE project_action_snapshots SET payload_json='{}' WHERE request_id=?", a.DecisionID)
	must(t, err, "corrupt snapshot")
	f.postAndServe(t, "inspect-invalid", "核对记录")
	if !strings.Contains(raw, a.ID) || strings.Contains(raw, "interrupt") {
		t.Fatalf("trusted invalid snapshot: %s", raw)
	}
	_, err = f.store.db.Exec("DROP TABLE project_action_snapshots")
	must(t, err, "old store")
	f.postAndServe(t, "inspect-old", "核对记录")
	if !strings.Contains(raw, a.ID) || strings.Contains(raw, "interrupt") {
		t.Fatalf("missing legacy approval: %s", raw)
	}
}

func TestProjectScheduledRunReplaced(t *testing.T) {
	ctx := t.Context()
	f := newCoordinateCutoverFixture(t, RouterModeCoordinate)
	f.switchToProjectWithEvidence()
	run := &Runflow{ID: "replacement", TaskID: "task-1", Revision: 1, Graph: wfDef(wfNode("worker", NodeKindAgent))}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "bind replacement")
	ev := f.addEvent(t, RouterEvent{Kind: RouterEventScheduledCheck, RunID: "old", InstanceKey: "project-check:old", TurnID: "scheduled-old", PayloadJSON: `{"cutover_generation":2,"due":1}`})
	f.router.runCoordinateEventTurn("task-1", RouterTrigger{RootID: f.root.ID, Event: &ev})
	if got := f.eventByID(t, "task-1", ev.ID); got.Status != RouterEventSkipped || f.modelCalls() != 0 {
		t.Fatalf("stale scheduled event: %+v", got)
	}
	if _, err := f.store.ProjectInbox().GetReceipt(ctx, "router-event:"+ev.ID); !errors.Is(err, ErrProjectInboxNotFound) {
		t.Fatalf("stale receipt: %v", err)
	}
	events := []projectTaskEventPayloadEvent{{TaskID: run.TaskID, RunID: "old", Reason: "router_event:scheduled_check"}, {TaskID: run.TaskID, RunID: run.ID, Reason: "router_event:scheduled_check"}}
	kept, err := projectTaskEventProjection(ctx, f.store.db, f.root.ID, events)
	if err != nil || len(kept) != 1 || kept[0].RunID != run.ID {
		t.Fatalf("queued check retargeted: %v %v", kept, err)
	}
}

// The #304 sequence in a single owner turn. No hand-written run revision
// advance, human approval or extra turn between the two tool calls.
func TestProjectOwnerRepairThenSchedule(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	id := f.tasks["task-a"]
	f.svc.SetApprovalCreator(nil)
	f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, id): {done: make(chan struct{})}}
	defer func() { f.svc.workflowDrives = nil }()
	_, err := f.store.db.Exec("UPDATE runflows SET revision=14 WHERE id=?", f.runID)
	must(t, err, "run revision")
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET execution_gen=6 WHERE id='node-closeout'")
	must(t, err, "execution generation")
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		turn, _ := ProjectContextTurnFromContext(ctx)
		turn.observeProjectRun(id, map[string]any{"run_state": "current", "run_id": f.runID, "revision": 14})
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		for _, call := range []struct {
			name string
			args map[string]any
		}{
			{"project_request_repair", map[string]any{"task_id": id, "run_id": f.runID, "node_run_id": "node-closeout", "instruction": "逐项核验，先完成独立项"}},
			{"project_schedule_check", map[string]any{"task_id": id, "at": time.Now().Add(time.Hour).Format(time.RFC3339), "reason": "复查本轮结果"}},
		} {
			tool, ok := tools[call.name]
			if !ok {
				return errors.New("missing " + call.name)
			}
			got, err := lcInvokeActionTool(ctx, tool, call.args)
			if err != nil || !got.Processed {
				return fmt.Errorf("%s %+v %v", call.name, got, err)
			}
		}
		return nil
	}
	f.postAndServe(t, "owner-repair-check", "继续处理原卡，稍后复查")
	row, err := f.store.RunflowNodeByID(t.Context(), "node-closeout")
	must(t, err, "node")
	run, err := f.store.RunflowByID(t.Context(), f.runID)
	must(t, err, "run")
	var checks int
	must(t, f.store.db.QueryRow("SELECT count(*) FROM router_events WHERE task_id=? AND run_id=? AND kind='scheduled_check'", id, f.runID).Scan(&checks), "events")
	if row.ExecutionGen != 7 || run.Revision != 15 || checks != 1 || row.Input["project_correction_gen"] != "7" {
		t.Fatalf("got gen %d rev %d checks %d input %+v", row.ExecutionGen, run.Revision, checks, row.Input)
	}
}
