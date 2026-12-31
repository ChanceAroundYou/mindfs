package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type planWakeCard struct {
	Planning *struct{ Blocked bool }
	Summary  struct {
		Next      string            `json:"next_action"`
		Step      string            `json:"next_step"`
		Reason    string            `json:"blocked_reason"`
		Sources   []projectWaitHint `json:"wait_sources"`
		Exception any               `json:"owner_exception"`
	}
}

// Use the normal read grant and exact project_tasks tool without posting
// another user message or touching the receipt being inspected.
func (f *planWakeFixture) readCard(id string) planWakeCard {
	f.t.Helper()
	ctx := f.t.Context()
	turn, err := f.rs.BeginProjectContextTurn(ctx, f.binds["main"], "")
	must(f.t, err, "inspection turn")
	defer func() { must(f.t, f.rs.FinishProjectContextTurn(ctx, turn), "end inspection") }()
	ctx = WithProjectContextTurn(ctx, turn)
	tools, err := f.svc.projectDialogToolSpecs(ctx, turn, ProjectDialogMessage{}, &ProjectContextRunInput{})
	must(f.t, err, "bind read tools")
	return f.queryCard(ctx, tools, id)
}

func (f *planWakeFixture) queryCard(ctx context.Context, tools []RouterToolSpec, id string) planWakeCard {
	f.t.Helper()
	for _, tool := range tools {
		if tool.Name != "project_tasks" {
			continue
		}
		raw, err := tool.Handler(ctx, []byte(`{"task":"`+id+`"}`))
		must(f.t, err, "read exact task")
		var detail struct{ Items []planWakeCard }
		must(f.t, json.Unmarshal([]byte(raw), &detail), "decode exact task")
		if len(detail.Items) != 1 || detail.Items[0].Summary.Next == "" {
			f.t.Fatalf("missing exact summary: %s", raw)
		}
		return detail.Items[0]
	}
	f.t.Fatal("project_tasks not bound")
	return planWakeCard{}
}

func (f *planWakeFixture) checkUnknownCard() {
	f.t.Helper()
	card := f.readCard(f.id)
	if card.Planning == nil || card.Planning.Blocked {
		f.t.Fatal("dependencies should be ready")
	}
	s := card.Summary
	f.t.Logf("planning.blocked=false reason=%q next=%s wait_sources=%d", s.Reason, s.Next, len(s.Sources))
	if s.Reason != "wake_consumed_unconfirmed" || s.Next != "inspect_action" || len(s.Sources) > 0 || s.Exception != nil ||
		!strings.Contains(s.Step, "wake") || !strings.Contains(s.Step, "turn") || !strings.Contains(s.Step, "operations") {
		f.t.Fatalf("unconfirmed consumption hidden by ready plan: %+v", s)
	}
}

// Hold the real result between the model return and the dispatcher's durable
// confirmation. Another read must not assume this turn succeeded.
func TestProjectWakePlanReadConfirmation(t *testing.T) {
	for _, reason := range []string{"plan_updated", "dependencies_ready"} {
		t.Run(reason, func(t *testing.T) {
			f := newPlanWake(t)
			ctx, main := t.Context(), f.binds["main"]
			if reason == "dependencies_ready" {
				f.finish(0)
				f.finish(1)
			}
			f.approve(t, f.propose(f.deps))
			f.sweep(1)
			msg, err := nextProjectDialogMessage(ctx, f.store, main)
			must(t, err, "old notice")
			request, ok := projectTaskEventRequestID(msg)
			if !ok || !strings.Contains(msg.Body, "reason="+reason+" ") {
				t.Fatal("wrong notice")
			}
			inspected := false
			f.next = func(ctx context.Context, req RouterAgentRequest) error {
				card := f.queryCard(ctx, req.Tools, f.id)
				if card.Planning == nil || card.Planning.Blocked != (reason == "plan_updated") ||
					card.Summary.Reason == "wake_consumed_unconfirmed" || len(card.Summary.Sources) != 0 || card.Summary.Next == "wait" {
					t.Errorf("own receipt classified as earlier: %+v", card.Summary)
				}
				inspected = true
				return nil
			}
			result, err := f.rs.runBoundDialogTurn(ctx, main, msg, 0)
			must(t, err, "run original turn")
			if !inspected {
				t.Fatal("original callback not invoked")
			}
			if reason == "dependencies_ready" {
				must(t, f.store.ReopenTask(ctx, f.deps[0]), "reopen")
			} else {
				f.finish(1)
			}
			f.finish(0)
			f.restart()
			before := f.modelCalls()
			for range 3 {
				f.sweep(1)
			}
			f.checkUnknownCard()
			r, err := f.store.ProjectInbox().GetReceipt(ctx, request)
			if err != nil || r.State != ProjectInboxConsumed || r.TurnID != result.Turn.TurnID {
				t.Fatalf("changed old receipt: %+v %v", r, err)
			}
			must(t, confirmProjectTaskEventProcessed(ctx, f.store, main, msg, result), "original receipt")
			if s := f.readCard(f.id).Summary; s.Reason == "wake_consumed_unconfirmed" || s.Next == "wait" || len(s.Sources) > 0 {
				t.Fatalf("settled claim is not a reliable wait: %+v", s)
			}
			f.sweep(1)
			f.sweep(2)
			_, fresh := f.readyMessage()
			if fresh == request {
				t.Fatal("replayed original turn")
			}
			f.consume(false)
			for range 3 {
				f.sweep(2)
			}
			if n := f.modelCalls() - before; n != 1 {
				t.Fatalf("got %d new calls", n)
			}
			t.Log("processed original receipt, cleared unknown, new readiness calls=1, runs=0")
		})
	}
}

func TestProjectWakePlanReadScope(t *testing.T) {
	for _, change := range []string{"run", "binding", "account", "no_account", "archive", "status", "terminal", "paused", "deferred"} {
		t.Run(change, func(t *testing.T) {
			f := newPlanWake(t)
			ctx := t.Context()
			f.approve(t, f.propose(f.deps))
			f.finish(0)
			f.finish(1)
			f.sweep(1)
			msg, req := f.readyMessage()
			must(t, f.svc.consumeProjectedDialogReceipt(ctx, f.binds["main"], msg, req, "dialog:"+msg.ID, msg.Body), "old consume")
			task, err := f.store.GetTask(ctx, f.id)
			must(t, err, "task before drift")
			switch change {
			case "run":
				err = f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "new-run", TaskID: f.id, Revision: 1, Graph: wfDef(wfNode("agent", NodeKindAgent))})
			case "binding":
				_, err = f.store.db.Exec("UPDATE project_contexts SET revision=revision+1 WHERE task_id=?", f.id)
			case "account":
				f.svc.SetApprovalUserProvider(func() string { return "other" })
			case "no_account":
				f.svc.SetApprovalUserProvider(func() string { return "" })
			case "status":
				err = f.store.UpdateTaskStatus(ctx, f.id, StatusRunning, false)
			case "archive":
				_, err = f.store.db.Exec("UPDATE tasks SET archived_at='2026-12-30T00:00:00Z' WHERE id=?", f.id)
			case "terminal":
				must(t, f.store.UpdateTaskStatus(ctx, f.id, StatusSuccess, true), "finish")
				if s := f.readCard(f.id).Summary; s.Reason == "wake_consumed_unconfirmed" || len(s.Sources) != 0 {
					t.Fatalf("terminal: %+v", s)
				}
				return
			case "paused":
				must(t, f.store.AddEvent(ctx, TaskEvent{ID: "pause", TaskID: f.id, Type: "task_paused", Payload: "{}", CreatedAt: f.now}), "pause")
				if s := f.readCard(f.id).Summary; s.Reason != "task_paused" || len(s.Sources) != 0 {
					t.Fatalf("pause hidden: %+v", s)
				}
				return
			case "deferred":
				svc, e := f.svc.ActivityServiceForRoot(f.rootID)
				must(t, e, "activity")
				_, _, err = svc.PostTaskMessage(ctx, TaskMessageInput{RootID: f.rootID, TaskID: f.id, Body: "later", Defer: true})
				must(t, err, "defer")
				f.checkUnknownCard()
				f.sweep(1)
				return
			}
			must(t, err, "change during read")
			if hints, err := projectWaitHints(ctx, f.svc, f.store, task, nil); err != nil || len(hints) > 0 {
				t.Fatalf("stale receipt after %s: %+v %v", change, hints, err)
			}
		})
	}
}

func TestProjectWakePlanReadMixedBatch(t *testing.T) {
	f := newPlanWake(t)
	ctx, main := t.Context(), f.binds["main"]
	f.finish(0)
	f.finish(1)
	f.approve(t, f.propose(f.deps))
	sibling, err := f.svc.CreateBoundProjectTask(ctx, CreateTaskInput{RootID: f.rootID, Name: "independent"}, main)
	must(t, err, "create sibling")
	other := sibling.Task.ID
	unrelated, err := f.svc.CreateBoundProjectTask(ctx, CreateTaskInput{RootID: f.rootID, Name: "no event"}, main)
	must(t, err, "create unrelated task")
	must(t, f.store.UpdateTaskLastError(ctx, other, "unresolved"), "other change")
	f.sweep(2)
	msg, req := f.readyMessage()
	if !strings.Contains(msg.Body, "task_id="+other+" ") {
		t.Fatal("expected shared batch")
	}
	must(t, f.svc.consumeProjectedDialogReceipt(ctx, main, msg, req, "dialog:"+msg.ID, msg.Body), "shared receipt")
	f.restart()
	f.checkUnknownCard()
	if s := f.readCard(other).Summary; s.Reason != "wake_consumed_unconfirmed" || len(s.Sources) > 0 {
		t.Fatalf("missing sibling claim: %+v", s)
	}
	if s := f.readCard(unrelated.Task.ID).Summary; s.Reason == "wake_consumed_unconfirmed" || s.Next == "wait" || len(s.Sources) > 0 {
		t.Fatal("unrelated task inherited receipt")
	}
}
