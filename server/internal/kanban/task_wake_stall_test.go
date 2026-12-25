package kanban

import (
	"context"
	"testing"
	"time"
)

type stallFixture struct {
	t       *testing.T
	ctx     context.Context
	svc     *Service
	store   *TaskStore
	rootID  string
	taskID  string
	runID   string
	session string
	calls   []TaskWakeBatch
	result  TaskWakeResult
	derr    error
}

func newTaskWakeStallFixture(t *testing.T, direct bool, started time.Time) *stallFixture {
	t.Helper()
	ctx := t.Context()
	svc, root := newTestService(t, nil)
	d, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Wake: TaskWakeTarget{UserID: "acct", SessionKey: "chat"}})
	must(t, err, "create task")
	store, err := svc.taskStore(root.ID)
	must(t, err, "store")
	stamp := started.UTC().Format(time.RFC3339Nano)
	if direct {
		_, err = store.db.Exec(`UPDATE tasks SET status='running',main_session_key='direct',started_at=?,updated_at=? WHERE id=?`, stamp, stamp, d.Task.ID)
		must(t, err, "direct running")
		return &stallFixture{t: t, ctx: ctx, svc: svc, store: store, rootID: root.ID, taskID: d.Task.ID, session: "direct", result: TaskWakeDelivered}
	}
	run := &Runflow{ID: "run-1", TaskID: d.Task.ID, Revision: 1, Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "n", Name: "test", Kind: NodeKindAgent}}}}
	must(t, store.CreateRunflowAndSetEngine(ctx, run), "run")
	must(t, store.UpsertRunflowNode(ctx, RunflowNode{ID: "attempt-1", RunID: run.ID, NodeID: "n", SessionKey: "sess-1", Status: RunflowNodeRunning, StartedAt: started, ExecutionGen: 1, BindingVersion: 1}), "node")
	_, err = store.db.Exec(`UPDATE tasks SET status='running',started_at=?,updated_at=? WHERE id=?`, stamp, stamp, d.Task.ID)
	must(t, err, "task running")
	return &stallFixture{t: t, ctx: ctx, svc: svc, store: store, rootID: root.ID, taskID: d.Task.ID, runID: run.ID, session: "sess-1", result: TaskWakeDelivered}
}

func (f *stallFixture) sweep(at time.Time) {
	f.t.Helper()
	err := f.svc.sweepTaskWake(f.ctx, f.store, "acct", at, func(_ context.Context, b TaskWakeBatch) (TaskWakeResult, error) {
		f.calls = append(f.calls, b)
		if f.derr != nil {
			return 0, f.derr
		}
		return f.result, nil
	})
	if err != nil && f.derr == nil {
		f.t.Fatalf("sweep: %v", err)
	}
}

func (f *stallFixture) events() []TaskWakeEvent {
	var out []TaskWakeEvent
	for _, b := range f.calls {
		out = append(out, b.Events...)
	}
	return out
}

func (f *stallFixture) probe(active bool, last time.Time) {
	f.svc.SetSessionLiveProbe(func(key string) (SessionLiveState, bool) {
		if key != f.session {
			return SessionLiveState{}, false
		}
		return SessionLiveState{Active: active, EventSeq: 1, LastEventAt: last}, true
	})
}

func (f *stallFixture) noteOutput(at time.Time) {
	f.svc.NoteSessionTurnOutput(f.ctx, f.rootID, f.session, at)
}

func TestLCTaskWakeStallFirstOutputStates(t *testing.T) {
	base := time.Now().UTC().Add(time.Hour)
	cases := []struct {
		name   string
		setup  func(f *stallFixture, start time.Time)
		want   int
		at     time.Duration
		reason string
	}{
		{name: "not_started", setup: func(f *stallFixture, start time.Time) {
			_, err := f.store.db.Exec(`UPDATE runflow_nodes SET status='running',started_at='' WHERE id='attempt-1'`)
			must(f.t, err, "clear started")
		}, at: 20 * time.Minute, want: 0},
		{name: "observer_disconnected", setup: func(f *stallFixture, start time.Time) {
			f.probe(false, time.Time{})
		}, at: 11 * time.Minute, want: 0},
		{name: "restart_unknown", setup: func(f *stallFixture, start time.Time) {}, at: 11 * time.Minute, want: 0},
		{name: "confirmed_no_output", setup: func(f *stallFixture, start time.Time) {
			f.probe(true, time.Time{})
		}, at: 10 * time.Minute, want: 1, reason: "stalled_turn"},
		{name: "known_watermark_before_start", setup: func(f *stallFixture, start time.Time) {
			f.noteOutput(start.Add(-5 * time.Minute))
		}, at: 10 * time.Minute, want: 1, reason: "stalled_turn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := base
			f := newTaskWakeStallFixture(t, false, start)
			f.sweep(start)
			tc.setup(f, start)
			f.sweep(start.Add(tc.at - time.Minute))
			if got := len(f.events()); got != 0 {
				t.Fatalf("early events = %+v", f.events())
			}
			f.sweep(start.Add(tc.at))
			events := f.events()
			if len(events) != tc.want {
				t.Fatalf("events = %+v, want %d", events, tc.want)
			}
			if tc.want > 0 {
				if events[0].Reason != tc.reason || events[0].TaskID != f.taskID || events[0].RunID != f.runID {
					t.Fatalf("event = %+v", events[0])
				}
				if f.calls[len(f.calls)-1].SessionKey != "chat" || f.calls[len(f.calls)-1].UserID != "acct" {
					t.Fatalf("recipient = %+v", f.calls[len(f.calls)-1].TaskWakeTarget)
				}
			}
		})
	}
}

func TestLCTaskWakeStallFirstOutputDirect(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, true, start)
	f.sweep(start)
	f.probe(true, start.Add(-time.Minute))
	f.sweep(start.Add(9 * time.Minute))
	if len(f.events()) != 0 {
		t.Fatalf("early events = %+v", f.events())
	}
	f.sweep(start.Add(10 * time.Minute))
	events := f.events()
	if len(events) != 1 || events[0].Reason != "stalled_turn" || events[0].RunID != "" {
		t.Fatalf("direct stall = %+v", events)
	}
}

func TestLCTaskWakeStallOutputAndRefreshDoNotHideNoProgress(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	f.svc.SetRouterToolCallReplayReader(&replayToolReader{blocks: map[string][]RouterToolCallBlock{
		f.session: {{TurnID: "turn-1", CallID: "c1", Title: "read", Status: "complete", Kind: "read"}},
	}})
	f.probe(true, time.Time{})
	f.sweep(start)
	f.noteOutput(start.Add(5 * time.Minute))
	f.sweep(start.Add(10 * time.Minute))
	f.noteOutput(start.Add(15 * time.Minute))
	f.noteOutput(start.Add(25 * time.Minute))
	_, err := f.store.db.Exec(`UPDATE tasks SET updated_at=? WHERE id=?`, start.Add(25*time.Minute).Format(time.RFC3339Nano), f.taskID)
	must(t, err, "card refresh")
	f.sweep(start.Add(25 * time.Minute))
	f.sweep(start.Add(29 * time.Minute))
	if len(f.events()) != 0 {
		t.Fatalf("early no-progress = %+v", f.events())
	}
	f.sweep(start.Add(30 * time.Minute))
	events := f.events()
	if len(events) != 1 || events[0].Reason != "stalled_no_progress" {
		t.Fatalf("no-progress = %+v", events)
	}
}

func TestLCTaskWakeStallProgressSourcesReset(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	cases := []struct {
		name  string
		setup func(f *stallFixture, at time.Time)
	}{
		{name: "runflow_event", setup: func(f *stallFixture, at time.Time) {
			_, err := f.store.AppendRunflowEvent(f.ctx, RunflowEvent{RunID: f.runID, NodeID: "n", RunflowNodeID: "attempt-1", Type: WorkflowEventNodeSessionBound, CreatedAt: at})
			must(f.t, err, "event")
		}},
		{name: "tool_result", setup: func(f *stallFixture, at time.Time) {
			f.svc.SetRouterToolCallReplayReader(&replayToolReader{blocks: map[string][]RouterToolCallBlock{
				f.session: {
					{TurnID: "turn-1", CallID: "c1", Title: "read", Status: "complete", Kind: "read"},
					{TurnID: "turn-1", CallID: "c2", Title: "write", Status: "complete", Kind: "edit"},
				},
			}})
		}},
		{name: "checkpoint", setup: func(f *stallFixture, at time.Time) {
			must(f.t, f.store.ProjectObserve().ensure(), "observe schema")
			_, err := f.store.db.Exec(`INSERT INTO project_observe_evidence(root_id,source_kind,source_id,change_version,signal,status,reason,evidence_json,observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				f.rootID, "external", f.taskID, "cp-1", "checkpoint", "pending", "checkpoint", `{"run_id":"run-1","kind":"checkpoint","checkpoint":"cp-1"}`, formatProjectWaitTime(at))
			must(f.t, err, "checkpoint")
		}},
		{name: "delivery_fact", setup: func(f *stallFixture, at time.Time) {
			_, err := f.store.db.Exec(`INSERT INTO project_delivery_outbox(request_id,root_id,task_id,payload_hash,request_json,state,created_at,updated_at,delivered_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				"del-1", f.rootID, f.taskID, "hash", "{}", "delivered", formatProjectWaitTime(at.Add(-time.Minute)), formatProjectWaitTime(at), formatProjectWaitTime(at))
			if err != nil {
				_, schemaErr := f.store.db.Exec(schemaProjectDeliveryDDL)
				must(f.t, schemaErr, "delivery schema")
				_, err = f.store.db.Exec(`INSERT INTO project_delivery_outbox(request_id,root_id,task_id,payload_hash,request_json,state,created_at,updated_at,delivered_at) VALUES(?,?,?,?,?,?,?,?,?)`,
					"del-1", f.rootID, f.taskID, "hash", "{}", "delivered", formatProjectWaitTime(at.Add(-time.Minute)), formatProjectWaitTime(at), formatProjectWaitTime(at))
			}
			must(f.t, err, "delivery")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskWakeStallFixture(t, false, start)
			f.svc.SetRouterToolCallReplayReader(&replayToolReader{blocks: map[string][]RouterToolCallBlock{
				f.session: {{TurnID: "turn-1", CallID: "c1", Title: "read", Status: "complete", Kind: "read"}},
			}})
			f.probe(true, start)
			f.sweep(start)
			f.noteOutput(start.Add(time.Minute))
			progressAt := start.Add(20 * time.Minute)
			tc.setup(f, progressAt)
			f.sweep(progressAt)
			f.sweep(progressAt.Add(29 * time.Minute))
			if len(f.events()) != 0 {
				t.Fatalf("early after progress = %+v", f.events())
			}
			f.sweep(progressAt.Add(30 * time.Minute))
			events := f.events()
			if len(events) != 1 || events[0].Reason != "stalled_no_progress" {
				t.Fatalf("after reset = %+v", events)
			}
		})
	}
}

func TestLCTaskWakeStallExemptions(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	cases := []struct {
		name  string
		setup func(f *stallFixture, at time.Time)
	}{
		{name: "explicit_approval", setup: func(f *stallFixture, at time.Time) {
			in := pendingAskApprovalInput()
			in.TaskID, in.RootID, in.RunflowID = f.taskID, f.rootID, f.runID
			ask, err := NewPendingAskStore(f.store.db).CreatePendingAsk(f.ctx, in)
			must(t, err, "approval")
			_, err = f.store.db.Exec(`UPDATE pending_asks SET status='executing',updated_at=? WHERE id=?`, at.Format(time.RFC3339Nano), ask.ID)
			must(t, err, "executing")
		}},
		{name: "long_tool", setup: func(f *stallFixture, at time.Time) {
			f.svc.SetRouterToolCallReplayReader(&replayToolReader{blocks: map[string][]RouterToolCallBlock{
				f.session: {{TurnID: "turn-1", CallID: "c1", Title: "build", Status: "running", Kind: "bash"}},
			}})
		}},
		{name: "persistent_wait", setup: func(f *stallFixture, at time.Time) {
			must(f.t, f.store.ProjectWait().ensure(), "wait schema")
			_, err := f.store.db.Exec(`INSERT INTO project_waits(wait_id,root_id,task_id,owner_ref,mode,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
				"wait-1", f.rootID, f.taskID, "owner", "any", "waiting", formatProjectWaitTime(at), formatProjectWaitTime(at))
			must(t, err, "wait")
		}},
		{name: "long_computation_pid", setup: func(f *stallFixture, at time.Time) {
			must(f.t, f.store.ProjectObserve().ensure(), "observe schema")
			_, err := f.store.db.Exec(`INSERT INTO project_observe_evidence(root_id,source_kind,source_id,change_version,signal,status,reason,evidence_json,observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				f.rootID, "external", f.taskID, "pid-1", "pending", "pending", "running", `{"run_id":"run-1","pid":12345}`, formatProjectWaitTime(at))
			must(t, err, "pid evidence")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskWakeStallFixture(t, false, start)
			f.probe(true, start)
			f.sweep(start)
			at := start.Add(5 * time.Minute)
			tc.setup(f, at)
			f.sweep(at)
			f.sweep(start.Add(35 * time.Minute))
			f.sweep(start.Add(36 * time.Minute))
			if len(f.events()) != 0 {
				t.Fatalf("stall while exempt = %+v", f.events())
			}
		})
	}
}

func TestLCTaskWakeStallToolExemptionEndsWithProgress(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	reader := &replayToolReader{blocks: map[string][]RouterToolCallBlock{f.session: {{CallID: "c1", Status: "running", Title: "build"}}}}
	f.svc.SetRouterToolCallReplayReader(reader)
	f.probe(true, start)
	f.sweep(start)
	f.noteOutput(start.Add(time.Minute))
	f.sweep(start.Add(35 * time.Minute))
	if len(f.events()) != 0 {
		t.Fatalf("running tool alerted = %+v", f.events())
	}
	reader.blocks[f.session][0].Status = "complete"
	f.sweep(start.Add(36 * time.Minute))
	f.sweep(start.Add(65 * time.Minute))
	if len(f.events()) != 0 {
		t.Fatalf("tool result did not reset = %+v", f.events())
	}
	f.sweep(start.Add(66 * time.Minute))
	events := f.events()
	if len(events) != 1 || events[0].Reason != "stalled_no_progress" {
		t.Fatalf("after tool completion = %+v", events)
	}
}
