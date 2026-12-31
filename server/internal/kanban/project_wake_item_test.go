package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

func holdWakeQuestion(t *testing.T, store *TaskStore, task string) func() {
	t.Helper()
	asks := NewPendingAskStore(store.db)
	ask, err := asks.CreatePendingAsk(t.Context(), PendingAskCreate{
		ID: newID("hold"), TaskID: task, Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		SessionKey: RouterQuestionPendingAskSession(task),
		Questions:  []PendingAskQuestion{{ID: "q", Question: "Continue?", Options: []PendingAskOption{{ID: "a", Label: "yes"}, {ID: "b", Label: "no"}}}},
	})
	must(t, err, "temporary pending question")
	return func() {
		_, err := asks.EndPendingAsk(t.Context(), ask.ID, PendingAskEnd{Outcome: PendingAskEndCancelled, ActorRole: PendingAskActorController})
		must(t, err, "withdraw question before next sweep")
	}
}

func TestProjectWakeItemParked(t *testing.T) {
	for _, mode := range []string{"skipped", "mixed", "unconfirmed", "processed"} {
		t.Run(mode, func(t *testing.T) {
			mixed := mode == "mixed" || mode == "unconfirmed"
			f, task, other := multitaskWakePair(t)
			n := parkProjectAttempt(t, f, task, 7, "blocked")
			if mixed {
				parkProjectAttempt(t, f, other, 1, "blocked")
			}
			f.sweepOK()
			msg, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
			must(t, err, "original")
			old := f.requestFor(task)
			first, sibling := "task_id="+task+" reason=node_parked", "task_id="+other+" reason=node_parked"
			if old == "" || !strings.Contains(msg.Body, first) || !strings.Contains(msg.Body, "execution_gen=7") || (f.requestFor(other) == old) != mixed {
				t.Fatalf("original batch: %s", msg.Body)
			}
			var seen []string
			f.agent.set(func(a *lcTaskEventAgent) {
				a.run = func(_ context.Context, req RouterAgentRequest) { seen = append(seen, req.Prompt) }
			})
			expected, evidence := 1, projectTaskEventEvidence(msg.ID)
			if mode == "skipped" {
				expected, evidence = 0, projectTaskEventSkippedEvidence(msg.ID)
			}
			var release func()
			if mode != "processed" {
				release = holdWakeQuestion(t, f.e.store, task)
			}
			if mode == "unconfirmed" {
				result, err := f.rs.runBoundDialogTurn(f.ctx, f.main, msg, 0)
				must(t, err, "original mixed turn")
				release()
				release = nil
				f.restart()
				for range 3 {
					f.advance(time.Minute)
					f.sweepOK()
				}
				assertWakeItemsHeld(t, f.e.store, old, result)
				if len(seen) != 1 || len(f.messages()) != 1 {
					t.Fatal("replayed unconfirmed mixed turn")
				}
				must(t, confirmProjectTaskEventProcessed(f.ctx, f.e.store, f.main, msg, result), "confirm original")
			} else {
				must(t, f.rs.dispatchProjectDialog(f.ctx, f.e.store, f.main, msg), "original dispatch")
			}
			oldReceipt := f.receipt(old)
			if oldReceipt.State != ProjectInboxProcessed || oldReceipt.ProcessEvidence != evidence || len(seen) != expected ||
				expected == 1 && (strings.Contains(seen[0], first) != (mode == "processed") || strings.Contains(seen[0], sibling) != mixed) {
				t.Fatalf("original receipt=%+v calls=%d", oldReceipt, len(seen))
			}
			t.Logf("original processed skipped=%t calls=%d parked_seen=%t", mode == "skipped", len(seen), mode == "processed")
			if release != nil {
				release() // no scan ever sees the question
			}
			f.restart()
			for range 3 {
				f.advance(time.Minute)
				f.sweepOK()
			}
			if mixed {
				prior, err := projectTaskEventPriorProjection(f.ctx, f.e.store, f.main, []ProjectDialogMessage{msg})
				must(t, err, "history after question disappeared")
				if len(prior) != 1 || strings.Contains(prior[0].Body, first) || !strings.Contains(prior[0].Body, sibling) {
					t.Fatal("history reintroduced filtered parked item or dropped its sibling")
				}
			}
			wantMessages := 1
			if mode != "processed" {
				wantMessages++
				current := f.requestFor(task)
				if current == old || current == "" || len(f.messages()) != wantMessages {
					t.Fatalf("unchanged parked gen7: messages=%d want=%d calls=%d", len(f.messages()), wantMessages, len(seen))
				}
				next, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
				must(t, err, "current")
				if !strings.Contains(next.Body, first) || strings.Contains(next.Body, sibling) || !strings.Contains(next.Body, n.ID) {
					t.Fatalf("wrong fresh items: %s", next.Body)
				}
				must(t, f.rs.dispatchProjectDialog(f.ctx, f.e.store, f.main, next), "current dispatch")
				expected++
				if len(seen) != expected || strings.Count(seen[expected-1], first) != 1 || strings.Contains(seen[expected-1], sibling) || f.receipt(current).ProcessEvidence != projectTaskEventEvidence(next.ID) {
					t.Fatal("missing fresh parked item in actual turn")
				}
			}
			f.restart()
			for range 3 {
				f.advance(time.Minute)
				f.sweepOK()
			}
			if f.receipt(old) != oldReceipt || len(f.messages()) != wantMessages || len(seen) != expected || int(f.agent.calls.Load()) != expected || len(f.wakes(task)) != wantMessages || len(f.wakes(other)) > 1 {
				t.Fatalf("replay or receipt change: messages=%d calls=%d", len(f.messages()), len(seen))
			}
			t.Logf("gen7 messages=%d calls=%d parked=1 original_unchanged=true", wantMessages, expected)
		})
	}
}

func TestProjectWakeItemPlan(t *testing.T) {
	for _, mode := range []string{"skipped", "mixed", "unconfirmed", "processed"} {
		for _, value := range []string{"", privateWakeError} {
			label := mode + "/clean"
			if value != "" {
				label = mode + "/old_error"
			}
			t.Run(label, func(t *testing.T) {
				f := newPlanWake(t)
				ctx, main := t.Context(), f.binds["main"]
				count := 0
				if value != "" {
					f.setError(value)
					count++
					f.sweep(count)
					f.consumeNotice("task_error", value, false, false)
					f.sweep(count)
				}
				f.finish(0)
				f.finish(1)
				f.approve(t, f.propose(f.deps))
				other := ""
				if mode == "mixed" || mode == "unconfirmed" {
					sibling, err := f.svc.CreateBoundProjectTask(ctx, CreateTaskInput{RootID: f.rootID, Name: "independent"}, main)
					must(t, err, "independent")
					other = "task_id=" + sibling.Task.ID + " reason=task_error"
					must(t, f.store.UpdateTaskLastError(ctx, sibling.Task.ID, "other"), "sibling")
					count++
				}
				count++
				f.sweep(count)
				msg, old := f.readyMessage()
				if other != "" && !strings.Contains(msg.Body, other) {
					t.Fatal("missing sibling")
				}
				if mode != "processed" {
					must(t, f.store.ReopenTask(ctx, f.deps[0]), "reopen before consumption")
				}
				before := f.modelCalls()
				expected, evidence := 1, projectTaskEventEvidence(msg.ID)
				if mode == "skipped" {
					expected, evidence = 0, projectTaskEventSkippedEvidence(msg.ID)
				}
				f.next = func(_ context.Context, r RouterAgentRequest) error {
					if strings.Contains(r.Prompt, "task_id="+f.id+" reason=dependencies_ready") != (mode == "processed") || other != "" && !strings.Contains(r.Prompt, other) {
						t.Error("wrong original projection")
					}
					return nil
				}
				if mode == "unconfirmed" {
					result, err := f.rs.runBoundDialogTurn(ctx, main, msg, 0)
					must(t, err, "original mixed turn")
					f.restart()
					for range 3 {
						f.sweep(count)
					}
					assertWakeItemsHeld(t, f.store, old, result)
					if f.modelCalls()-before != 1 {
						t.Fatal("replayed unconfirmed plan")
					}
					must(t, confirmProjectTaskEventProcessed(ctx, f.store, main, msg, result), "original receipt")
				} else {
					must(t, f.rs.dispatchProjectDialog(ctx, f.store, main, msg), "original")
				}
				r, err := f.store.ProjectInbox().GetReceipt(ctx, old)
				must(t, err, "old receipt")
				if r.State != ProjectInboxProcessed || r.ProcessEvidence != evidence || f.modelCalls()-before != expected {
					t.Fatalf("receipt=%+v calls=%d", r, f.modelCalls()-before)
				}
				t.Logf("ready processed skipped=%t calls=%d ready_seen=%t", mode == "skipped", expected, mode == "processed")
				if mode == "processed" {
					must(t, f.store.ReopenTask(ctx, f.deps[0]), "reopen after consumption")
				}
				f.restart()
				f.sweep(count)
				if mode != "processed" {
					count++
					f.sweep(count)
					plan, req := f.errorNotice("plan_updated")
					if old == req || other != "" && strings.Contains(plan.Body, other) {
						t.Fatal("old request or sibling repeated")
					}
					f.consumeNotice("plan_updated", value, true, true)
					expected++
				}
				for range 3 {
					f.sweep(count)
				}
				f.finish(0)
				count++
				f.sweep(count)
				next, req := f.readyMessage()
				if req == old || other != "" && strings.Contains(next.Body, other) {
					t.Fatal("wrong next readiness")
				}
				f.consumeNotice("dependencies_ready", value, true, false)
				f.restart()
				for range 3 {
					f.sweep(count)
				}
				after, err := f.store.ProjectInbox().GetReceipt(ctx, old)
				must(t, err, "original unchanged")
				if after != r || f.modelCalls()-before != expected+1 {
					t.Fatalf("replayed receipt or calls=%d", f.modelCalls()-before)
				}
			})
		}
	}
}

func assertWakeItemsHeld(t *testing.T, store *TaskStore, request string, result ProjectContextRunResult) {
	t.Helper()
	r, err := store.ProjectInbox().GetReceipt(t.Context(), request)
	must(t, err, "unconfirmed receipt")
	var held int
	must(t, store.db.QueryRow(`SELECT count(*) FROM project_wait_wakeups q JOIN project_task_cutover_claims c
 ON c.task_id=q.source_id AND c.root_id=q.root_id AND c.effect_id=q.claimed_by
 WHERE q.claimed_by=? AND q.status='claimed' AND c.state='claimed'`, request).Scan(&held), "original claims")
	if r.State != ProjectInboxConsumed || r.TurnID != result.Turn.TurnID || held != 2 {
		t.Fatalf("unconfirmed receipt=%+v held=%d", r, held)
	}
	t.Log("unconfirmed mixed receipt after reopen: claims=2 unchanged sweeps=3")
}
