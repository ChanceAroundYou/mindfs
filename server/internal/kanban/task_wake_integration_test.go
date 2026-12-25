package kanban

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLCTaskWakeStallReadLoop(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	reader := &replayToolReader{blocks: map[string][]RouterToolCallBlock{}}
	f.svc.SetRouterToolCallReplayReader(reader)
	f.probe(true, start)
	for minute := 0; minute <= 30; minute += 5 {
		at := start.Add(time.Duration(minute) * time.Minute)
		f.noteOutput(at)
		reader.blocks[f.session] = append(reader.blocks[f.session], RouterToolCallBlock{TurnID: "turn", CallID: fmt.Sprint(minute), Status: "complete", Kind: "read", Title: "Read file"})
		f.sweep(at)
	}
	if got := f.events(); len(got) != 1 || got[0].Reason != "stalled_no_progress" {
		t.Fatalf("repeated reads masked lack of progress: %+v", got)
	}
}

func TestLCTaskWakeStallSilentHeartbeat(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	f.probe(true, time.Time{})
	f.sweep(start)
	f.sweep(start.Add(10 * time.Minute))
	stallDecision(t, f, "silent", string(RouterDecisionApplied), start.Add(30*time.Minute))
	_, err := f.store.db.Exec(`UPDATE router_decisions SET trigger_kind='turn_heartbeat',actions_json='[{"kind":"silent"}]' WHERE id='silent'`)
	must(t, err, "heartbeat")
	f.sweep(start.Add(40 * time.Minute))
	if got := f.events(); len(got) != 2 || got[1].Phase != "escalated" {
		t.Fatalf("silent heartbeat hid escalation: %+v", got)
	}
}

func TestLCProjectTaskEventStallDetails(t *testing.T) {
	f := newLCTaskEventFixture(t, "proj_stall")
	b := f.ensureBinding(t, f.ref)
	ev := TaskWakeEvent{TaskID: "task_a", RunID: "run_a", Reason: "stalled_turn", Number: 8, Phase: "escalated", Attempt: "attempt-2", At: "2026-12-25T15:00:00Z", Version: "v-2"}
	batch := lcTaskEventBatch(f.root, "wake-escalate", ev)
	msg, _, err := f.postEvent(t, t.Context(), b, batch)
	must(t, err, "post event")
	for _, value := range []string{ev.Phase, ev.Attempt, ev.At} {
		if !strings.Contains(msg.Body, value) {
			t.Errorf("missing %s in %s", value, msg.Body)
		}
	}
	batch.Events[0].Phase = "notice"
	if _, _, err = f.postEvent(t, t.Context(), b, batch); !errors.Is(err, ErrProjectInboxConflict) {
		t.Errorf("different phase, same request: %v", err)
	}
}

func TestLCTaskWakeStallAfterRealOutput(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	f.probe(true, start.Add(time.Minute))
	f.noteOutput(start.Add(time.Minute))
	f.sweep(start.Add(11 * time.Minute))
	if got := f.events(); len(got) != 1 || got[0].Reason != "stalled_turn" {
		t.Fatalf("lost known idle watermark: %+v", got)
	}
}

func TestLCTaskWakeStallPreviousRunCheckpoint(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	f.probe(true, time.Time{})
	f.sweep(start)
	_, err := f.store.db.Exec(`INSERT INTO project_observe_evidence(root_id,source_kind,source_id,change_version,signal,status,reason,evidence_json,observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		f.rootID, "external", f.taskID, "old", "checkpoint", "pending", "checkpoint", `{"run_id":"old","kind":"checkpoint","checkpoint":"old"}`, formatProjectWaitTime(start.Add(time.Minute)))
	must(t, err, "previous run")
	f.sweep(start.Add(10 * time.Minute))
	if got := f.events(); len(got) != 1 || got[0].Reason != "stalled_turn" {
		t.Fatalf("old checkpoint suppressed alert: %+v", got)
	}
}

func TestLCTaskWakeStallEncodedCheckpoint(t *testing.T) {
	start := time.Now().UTC().Add(time.Hour)
	f := newTaskWakeStallFixture(t, false, start)
	f.probe(true, time.Time{})
	f.sweep(start)
	ev := ProjectObserveEvidence{SourceKind: ProjectWaitSourceExternal, SourceID: "source", RunID: f.runID, Kind: ProjectObserveCheckpoint, Checkpoint: "step-1", HeartbeatTTL: time.Minute}
	at := start.Add(9 * time.Minute)
	class, err := ClassifyProjectObservation(ev, at)
	must(t, err, "checkpoint")
	o := f.store.ProjectObserve()
	o.now = func() time.Time { return at }
	must(t, o.recordEvidence(f.ctx, f.rootID, ev, class, projectObserveWaitObservation(ev, class)), "persist")
	f.sweep(start.Add(11 * time.Minute))
	if got := f.events(); len(got) != 0 {
		t.Fatalf("ignored encoded checkpoint: %+v", got)
	}
}
