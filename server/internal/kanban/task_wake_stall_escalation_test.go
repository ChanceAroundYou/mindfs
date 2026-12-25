package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func stallDecision(t *testing.T, f *stallFixture, id, status string, at time.Time) {
	t.Helper()
	stamp := formatProjectWaitTime(at)
	_, err := f.store.db.Exec(`INSERT INTO router_decisions(id,task_id,root_id,trigger_kind,turn_id,status,actions_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET status=excluded.status,updated_at=excluded.updated_at`,
		id, f.taskID, f.rootID, RouterTriggerStartup, "turn-"+id, status, "[]", stamp, stamp)
	must(t, err, "decision")
}

func TestLCTaskWakeStallEscalationOnceAndVisible(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	f.probe(true, time.Time{})
	f.sweep(start)
	f.sweep(start.Add(10 * time.Minute))
	if len(f.calls) != 1 || len(f.calls[0].Events) != 1 {
		t.Fatalf("notice = %+v", f.calls)
	}
	first := f.calls[0].Events[0]
	if first.Reason != "stalled_turn" || f.calls[0].SessionKey != "chat" || f.calls[0].UserID != "acct" {
		t.Fatalf("notice = %+v", f.calls[0])
	}
	f.sweep(start.Add(39 * time.Minute))
	if len(f.calls) != 1 {
		t.Fatalf("early escalation = %+v", f.calls)
	}
	f.sweep(start.Add(40 * time.Minute))
	if len(f.calls) != 2 || len(f.calls[1].Events) != 1 {
		t.Fatalf("escalation = %+v", f.calls)
	}
	esc := f.calls[1].Events[0]
	if esc.TaskID != f.taskID || esc.RunID != f.runID || esc.Reason != "stalled_turn" || f.calls[1].SessionKey != "chat" {
		t.Fatalf("escalation event = %+v batch=%+v", esc, f.calls[1])
	}
	events, err := f.store.ListEvents(f.ctx, f.taskID)
	must(t, err, "events")
	var note *TaskEvent
	for i := range events {
		if events[i].Type == TaskEventRouterNote {
			note = &events[i]
		}
	}
	if note == nil {
		t.Fatalf("no visible router note in %+v", events)
	}
	if !strings.Contains(note.Payload, "介入") || !strings.Contains(note.Payload, "stalled_turn") {
		t.Fatalf("router note payload = %s", note.Payload)
	}
	task, err := f.store.GetTask(f.ctx, f.taskID)
	must(t, err, "get task")
	if task.RouterAlert == nil || task.RouterAlert.Kind != string(RouterEventTurnStalled) {
		t.Fatalf("router alert = %+v", task.RouterAlert)
	}
	f.sweep(start.Add(2 * time.Hour))
	if len(f.calls) != 2 {
		t.Fatalf("repeated escalation = %+v", f.calls)
	}
	reopened, err := NewTaskStore(f.store.root)
	must(t, err, "reopen")
	defer reopened.Close()
	if err := f.svc.sweepTaskWake(f.ctx, reopened, "acct", start.Add(3*time.Hour), func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
		f.calls = append(f.calls, b)
		return TaskWakeDelivered, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("restart replayed escalation = %+v", f.calls)
	}
	var status, nodeStatus string
	must(t, f.store.db.QueryRow(`SELECT status FROM tasks WHERE id=?`, f.taskID).Scan(&status), "task status")
	must(t, f.store.db.QueryRow(`SELECT status FROM runflow_nodes WHERE id='attempt-1'`).Scan(&nodeStatus), "node status")
	var runs int
	must(t, f.store.db.QueryRow(`SELECT COUNT(*) FROM runflows WHERE task_id=?`, f.taskID).Scan(&runs), "runs")
	if status != StatusRunning || nodeStatus != RunflowNodeRunning || runs != 1 {
		t.Fatalf("escalation mutated execution: task=%s node=%s runs=%d", status, nodeStatus, runs)
	}
}

func TestLCTaskWakeStallEscalationRetriesSameRequest(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	f.probe(true, time.Time{})
	f.sweep(start)
	f.sweep(start.Add(10 * time.Minute))
	if len(f.calls) != 1 {
		t.Fatalf("notice = %+v", f.calls)
	}
	f.derr = errors.New("delivery unavailable")
	f.sweep(start.Add(40 * time.Minute))
	if len(f.calls) != 2 || f.calls[1].RequestID == "" {
		t.Fatalf("failed escalation = %+v", f.calls)
	}
	failedRequest := f.calls[1].RequestID
	f.sweep(start.Add(40*time.Minute + 4*time.Second))
	if len(f.calls) != 2 {
		t.Fatalf("retry before backoff = %+v", f.calls)
	}
	f.derr = nil
	f.sweep(start.Add(40*time.Minute + 6*time.Second))
	if len(f.calls) != 3 || f.calls[2].RequestID != failedRequest {
		t.Fatalf("retry request changed: failed=%s calls=%+v", failedRequest, f.calls)
	}
	events, err := f.store.ListEvents(f.ctx, f.taskID)
	must(t, err, "events")
	var notes int
	for _, ev := range events {
		if ev.Type == TaskEventRouterNote {
			var payload map[string]any
			must(t, json.Unmarshal([]byte(ev.Payload), &payload), "note json")
			if payload["body"] == "" {
				t.Fatalf("empty note payload: %+v", payload)
			}
			notes++
		}
	}
	if notes != 1 {
		t.Fatalf("visible notes = %d, want 1", notes)
	}
	f.sweep(start.Add(2 * time.Hour))
	if len(f.calls) != 3 {
		t.Fatalf("escalation replayed = %+v", f.calls)
	}
}

func TestLCTaskWakeStallEscalationHandlingEvidence(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	t.Run("applying_decision", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		stallDecision(t, f, "dec-1", string(RouterDecisionApplying), start.Add(15*time.Minute))
		f.sweep(start.Add(40 * time.Minute))
		f.sweep(start.Add(70 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("escalated during applying = %+v", f.calls)
		}
		stallDecision(t, f, "dec-1", string(RouterDecisionApplied), start.Add(75*time.Minute))
		f.sweep(start.Add(75 * time.Minute))
		f.sweep(start.Add(104 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("early after handling = %+v", f.calls)
		}
		f.sweep(start.Add(105 * time.Minute))
		if len(f.calls) != 2 {
			t.Fatalf("escalation after handling = %+v", f.calls)
		}
	})
	t.Run("queued_follow_up", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		_, err := f.store.db.Exec(`INSERT INTO message_queue(id,root_id,task_id,target_kind,state,body,idempotency_key,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			"mq-1", f.rootID, f.taskID, MessageTargetRouter, string(MessageStateQueued), "follow up", "follow-1", formatProjectWaitTime(start.Add(15*time.Minute)))
		must(t, err, "queue message")
		f.sweep(start.Add(40 * time.Minute))
		f.sweep(start.Add(80 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("escalated with queued follow-up = %+v", f.calls)
		}
		_, err = f.store.db.Exec(`DELETE FROM message_queue WHERE id='mq-1'`)
		must(t, err, "delete message")
		f.sweep(start.Add(81 * time.Minute))
		if len(f.calls) != 2 {
			t.Fatalf("escalation after follow-up ended = %+v", f.calls)
		}
	})
}

func TestLCTaskWakeStallRunChangeAndRecovery(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	t.Run("run_change", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		_, err := f.store.db.Exec(`UPDATE task_execution_engines SET engine='',runflow_id='' WHERE task_id=?`, f.taskID)
		must(t, err, "unbind old run")
		run2 := &Runflow{ID: "run-2", TaskID: f.taskID, Revision: 2, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n2", Name: "test2", Kind: NodeKindAgent}}}}
		must(t, f.store.CreateRunflowAndSetEngine(f.ctx, run2), "run2")
		start2 := start.Add(20 * time.Minute)
		must(t, f.store.UpsertRunflowNode(f.ctx, RunflowNode{ID: "attempt-2", RunID: run2.ID, NodeID: "n2", SessionKey: "sess-2", Status: RunflowNodeRunning, StartedAt: start2, ExecutionGen: 1, BindingVersion: 1}), "node2")
		f.svc.SetSessionLiveProbe(func(key string) (SessionLiveState, bool) {
			if key == "sess-1" || key == "sess-2" {
				return SessionLiveState{Active: true, EventSeq: 1}, true
			}
			return SessionLiveState{}, false
		})
		f.sweep(start.Add(25 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("old escalation leaked after run change: %+v", f.calls)
		}
		f.sweep(start2.Add(10 * time.Minute))
		if len(f.calls) != 2 || f.calls[1].Events[0].RunID != run2.ID || f.calls[1].Events[0].Reason != "stalled_turn" {
			t.Fatalf("new run notice = %+v", f.calls)
		}
		f.sweep(start2.Add(39 * time.Minute))
		if len(f.calls) != 2 {
			t.Fatalf("early new-run escalation = %+v", f.calls)
		}
	})
	t.Run("recovery_new_anomaly", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		progressAt := start.Add(15 * time.Minute)
		must(t, f.store.ProjectObserve().ensure(), "observe schema")
		_, err := f.store.db.Exec(`INSERT INTO project_observe_evidence(root_id,source_kind,source_id,change_version,signal,status,reason,evidence_json,observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			f.rootID, "external", f.taskID, "cp-1", "checkpoint", "pending", "checkpoint", `{"run_id":"run-1","kind":"checkpoint","checkpoint":"cp-1"}`, formatProjectWaitTime(progressAt))
		must(t, err, "checkpoint")
		f.sweep(progressAt)
		f.sweep(progressAt.Add(29 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("no-progress before recovery window = %+v", f.calls)
		}
		f.sweep(progressAt.Add(30 * time.Minute))
		if len(f.calls) != 2 || f.calls[1].Events[0].Reason != "stalled_no_progress" {
			t.Fatalf("new anomaly after recovery = %+v", f.calls)
		}
		f.sweep(progressAt.Add(59 * time.Minute))
		if len(f.calls) != 2 {
			t.Fatalf("early second escalation = %+v", f.calls)
		}
		f.sweep(progressAt.Add(60 * time.Minute))
		if len(f.calls) != 3 {
			t.Fatalf("second anomaly escalation = %+v", f.calls)
		}
	})
}

func TestLCTaskWakeStallTerminalPauseArchivePriority(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	t.Run("terminal_wins", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		must(t, f.store.UpdateTaskStatus(f.ctx, f.taskID, StatusSuccess, true), "success")
		f.sweep(start.Add(25 * time.Minute))
		if len(f.calls) != 2 || f.calls[1].Events[0].Reason != "success" {
			t.Fatalf("terminal priority = %+v", f.calls)
		}
		f.sweep(start.Add(2 * time.Hour))
		if len(f.calls) != 2 {
			t.Fatalf("escalated terminal task = %+v", f.calls)
		}
	})
	t.Run("paused", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		_, err := f.store.db.Exec(`INSERT INTO task_events(id,task_id,stage_run_id,type,payload_json,created_at) VALUES('pause-1',?,'','task_paused','{}',?)`,
			f.taskID, formatProjectWaitTime(start.Add(12*time.Minute)))
		must(t, err, "pause event")
		f.sweep(start.Add(40 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("paused task escalated = %+v", f.calls)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		_, err := f.store.db.Exec(`UPDATE tasks SET status='cancelled',updated_at=? WHERE id=?`, start.Add(12*time.Minute).Format(time.RFC3339Nano), f.taskID)
		must(t, err, "cancel status")
		_, err = f.store.db.Exec(`INSERT INTO task_events(id,task_id,stage_run_id,type,payload_json,created_at) VALUES('cancel-1',?,'','cancelled','{}',?)`,
			f.taskID, formatProjectWaitTime(start.Add(12*time.Minute)))
		must(t, err, "cancel event")
		f.sweep(start.Add(40 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("cancelled task escalated = %+v", f.calls)
		}
	})
	t.Run("archived", func(t *testing.T) {
		f := newTaskWakeStallFixture(t, false, start)
		f.probe(true, time.Time{})
		f.sweep(start)
		f.sweep(start.Add(10 * time.Minute))
		_, err := f.store.db.Exec(`UPDATE tasks SET archived_at=? WHERE id=?`, start.Add(12*time.Minute).Format(time.RFC3339Nano), f.taskID)
		must(t, err, "archive")
		f.sweep(start.Add(40 * time.Minute))
		if len(f.calls) != 1 {
			t.Fatalf("archived task escalated = %+v", f.calls)
		}
	})
}
