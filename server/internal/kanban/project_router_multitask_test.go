package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Use the service boundary below the workspace HTTP adapter. The fixture
// supplies the split identity, user decisions and model replies.
func multitaskIntake(t *testing.T, f *lcDialogActionFixture, key string, delegated bool) string {
	t.Helper()
	ctx := WithProjectTaskSplit(t.Context(), ProjectTaskSplit{MessageID: key, Sequence: 0, Goal: "goal-" + key})
	in := CreateTaskInput{RootID: f.rootID, Name: key, Input: "work-" + key}
	d, replay, complete, err := f.svc.CreateProjectTaskOnce(ctx, in)
	if err != nil || replay || complete || d.Task.ID == "" {
		t.Fatalf("create %s: replay=%v complete=%v err=%v", key, replay, complete, err)
	}
	id := d.Task.ID
	pre, err := f.svc.ProjectPilotPreflight(ctx, f.rootID, id)
	if err != nil || pre.BindingState != ProjectPilotBindingNone || pre.Generation != 0 {
		t.Fatalf("before takeover: %+v %v", pre, err)
	}
	_, err = f.svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: f.rootID, Ref: f.ref,
		ContextKey: ProjectTaskContextKey(id), OwnerID: f.mainBinding(t).OwnerID, TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	pre, err = f.svc.ProjectPilotFreezeTask(ctx, f.rootID, id, pre.Generation)
	if err != nil || !pre.Frozen || pre.Generation != 1 {
		t.Fatalf("freeze: %+v %v", pre, err)
	}
	pre, err = f.svc.ProjectPilotSwitchToProjectTask(ctx, f.rootID, id, pre.Generation)
	if err != nil || pre.Frozen || pre.Generation != 2 || pre.Owner != ProjectCutoverSideProject {
		t.Fatalf("switch: %+v %v", pre, err)
	}
	if delegated {
		pre, err = f.svc.ProjectPilotRegister(ctx, f.rootID, id, pre.Generation, f.svc.ApprovalUser(), time.Hour)
	} else {
		pre, err = f.svc.BindProjectTask(ctx, f.rootID, id, pre.Generation, f.svc.ApprovalUser())
	}
	if err != nil || !pre.Pilot.Eligible || pre.Pilot.TaskID != id || !pre.MainSameGeneration {
		t.Fatalf("bind: %+v %v", pre, err)
	}
	if err = f.svc.CompleteProjectTaskIntake(ctx, f.rootID, id); err != nil {
		t.Fatal(err)
	}
	again, replay, complete, err := f.svc.CreateProjectTaskOnce(ctx, in)
	if err != nil || !replay || !complete || again.Task.ID != id {
		t.Fatalf("intake replay: %s %v %v %v", again.Task.ID, replay, complete, err)
	}
	return id
}

func multitaskProposal(t *testing.T, f *lcDialogActionFixture, id string) (PendingAsk, lcActionToolReply) {
	t.Helper()
	var reply lcActionToolReply
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		reply, err = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, id, "notice-"+id))
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "checked"}, err
	}
	msg := f.postAndServe(t, "start-"+id, "start "+id)
	f.agent.run = nil
	ask := mustResumeAsk(t, f, msg.ID)
	if ask.TaskID != id || reply.TaskID != id || reply.ActionID != f.dialogActionID(msg.ID, 0) {
		t.Fatalf("wrong approval: ask=%s task=%s reply=%+v", ask.ID, ask.TaskID, reply)
	}
	return ask, reply
}

func TestProjectRouterMultitaskApprovalAndLateEvent(t *testing.T) {
	ctx := t.Context()
	agent := &lcDialogActionAgent{}
	svc, rs, root := newLCService(t, agent)
	f := &lcDialogActionFixture{svc: svc, rs: rs, rootID: root, ref: lcRef(root, "multitask", "isolate"), agent: agent, store: rs.taskStore()}
	main, err := svc.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: root, Ref: f.ref, ContextKey: ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	user := func() string { return "operator" }
	life := NewPendingAskApprovalLifecycle(svc, user)
	svc.SetApprovalCreator(life)
	svc.SetApprovalUserProvider(user)
	// A delegated routine graph requires approval. The owner can start B directly.
	a := multitaskIntake(t, f, "A", true)
	askA, proposal := multitaskProposal(t, f, a)
	if askA.Status != PendingAskStatusPending || proposal.Started || proposal.State != "approval_requested" || f.mustActionState(t).Runflows != 0 {
		t.Fatalf("A must wait before B exists: %+v %s", proposal, askA.Status)
	}
	b := multitaskIntake(t, f, "B", false)
	askB, started := multitaskProposal(t, f, b)
	runB := started.RunID
	if a == b || askA.ID == askB.ID || askA.DecisionID == askB.DecisionID || !started.Started || runB == "" || askB.Status != PendingAskStatusExecuted || askB.DecidedBy != PendingAskActorController {
		t.Fatalf("independent owner start: %+v %s %s", started, askB.Status, askB.DecidedBy)
	}
	unchanged, err := NewPendingAskStore(f.store.db).GetPendingAsk(ctx, askA.ID)
	if err != nil || !reflect.DeepEqual(unchanged, askA) || f.mustActionState(t).Runflows != 1 {
		t.Fatalf("A changed while B started: %s %v", unchanged.Status, err)
	}
	claimed := claimResume(t, life, askA)
	res, err := svc.ResumeApprovedProjectAction(ctx, claimed)
	if err != nil || !res.Started || res.RunID == "" {
		t.Fatalf("start A: %+v %v", res, err)
	}
	runA := res.RunID
	again, err := svc.ResumeApprovedProjectAction(ctx, claimed)
	if err != nil || again.RunID != runA {
		t.Fatalf("replay A: %+v %v", again, err)
	}
	if runA == runB {
		t.Fatal("same run for A and B")
	}
	checkRuns := func() {
		t.Helper()
		if state := f.mustActionState(t); state.Runflows != 2 {
			t.Fatalf("unexpected effects: %+v", state)
		}
		for id, run := range map[string]string{a: runA, b: runB} {
			engine, err := f.store.TaskEngine(ctx, id)
			if err != nil || engine.RunflowID != run {
				t.Fatalf("binding %s: %+v %v", id, engine, err)
			}
			r, err := f.store.RunflowByID(ctx, run)
			if err != nil || r == nil || r.TaskID != id {
				t.Fatalf("run %s: %+v %v", run, r, err)
			}
		}
	}
	checkRuns()
	// Inject the two source events in order and deliver B before A.
	router := NewRouterStore(f.store.db)
	record := func(task, run string, kind RouterEventKind) RouterEvent {
		t.Helper()
		ev, created, err := router.InsertEvent(ctx, RouterEvent{RootID: root, TaskID: task, RunID: run, Kind: kind, InstanceKey: run})
		if err != nil || !created {
			t.Fatalf("insert %s: %v %v", task, created, err)
		}
		return ev
	}
	evA := record(a, runA, RouterEventRunFailed)
	evB := record(b, runB, RouterEventRunSettled)
	deliver := func(ev RouterEvent, reason string) ProjectInboxReceipt {
		t.Helper()
		batch := lcTaskEventBatch(root, "wake-"+ev.ID, TaskWakeEvent{TaskID: ev.TaskID, RunID: ev.RunID, EventID: ev.ID, Reason: reason})
		msg, created, err := svc.PostProjectTaskEvent(ctx, main, batch)
		if err != nil || !created {
			t.Fatalf("post: %v %v", created, err)
		}
		received, err := f.store.ProjectInbox().GetReceipt(ctx, batch.RequestID)
		if err != nil || received.State != ProjectInboxReceived {
			t.Fatalf("before dispatch: %+v %v", received, err)
		}
		cancel, done := lcStartServe(t, svc, rs, main)
		defer lcStopServe(t, cancel, done)
		inbox := f.store.ProjectInbox()
		waitForCondition(t, func() bool {
			r, err := inbox.GetReceipt(ctx, batch.RequestID)
			return err == nil && r.State == ProjectInboxProcessed
		})
		again, created, err := svc.PostProjectTaskEvent(ctx, main, batch)
		if err != nil || created || again.ID != msg.ID {
			t.Fatalf("event replay: %v %v", created, err)
		}
		r, err := inbox.GetReceipt(ctx, batch.RequestID)
		if err != nil || r.TurnID != "dialog:"+msg.ID || r.ProcessEvidence != "event:"+msg.ID {
			t.Fatalf("receipt: %+v %v", r, err)
		}
		t.Logf("task=%s run=%s event=%s kind=%s request=%s turn=%s", ev.TaskID, ev.RunID, ev.ID, ev.Kind, r.RequestID, r.TurnID)
		return r
	}
	rb := deliver(evB, "review")
	before, err := f.store.GetTask(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	// B is eligible in the main dialogue. The A-only event must exclude it.
	agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turn, ok := ProjectContextTurnFromContext(ctx)
		if !ok || turn == nil || len(turn.dialogTargets) != 1 || turn.dialogTargets[a] == nil {
			t.Error("late A event must target A alone")
		}
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		_, err = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, b, "wrong task"))
		if !errors.Is(err, ErrProjectDialogActionNotPiloted) {
			t.Errorf("cross-task action: %v", err)
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "checked A"}, nil
	}
	ra := deliver(evA, "run_failed")
	after, err := f.store.GetTask(ctx, b)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("B changed on late A: %+v -> %+v %v", before, after, err)
	}
	got, err := f.store.ProjectInbox().GetReceipt(ctx, rb.RequestID)
	if err != nil || !reflect.DeepEqual(got, rb) || ra.TurnID == rb.TurnID {
		t.Fatalf("B receipt changed: %+v %v", got, err)
	}
	checkRuns()
	multitaskInspect(t, f, evA, evB)
}

func multitaskInspect(t *testing.T, f *lcDialogActionFixture, events ...RouterEvent) {
	t.Helper()
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "operator", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		return "", errors.New("unexpected intake")
	}
	called := false
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		called = true
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		for _, ev := range events {
			for _, view := range []string{"tasks", "preflight", "routing", "wake"} {
				name := "project_inspect"
				args := map[string]string{"task": ev.TaskID}
				if view == "tasks" {
					name = "project_tasks"
				} else {
					args["view"] = view
				}
				raw, err := json.Marshal(args)
				if err != nil || tools[name].Handler == nil {
					return RouterAgentResult{}, fmt.Errorf("missing %s: %v", name, err)
				}
				out, err := tools[name].Handler(ctx, raw)
				var result struct {
					TaskID     string `json:"task_id"`
					Eligible   bool
					Generation int
					Items      []map[string]any
				}
				if err != nil || json.Unmarshal([]byte(out), &result) != nil {
					return RouterAgentResult{}, fmt.Errorf("%s: %s %v", view, out, err)
				}
				ok := false
				if view == "preflight" {
					ok = result.TaskID == ev.TaskID && result.Eligible && result.Generation == 2
				} else if len(result.Items) == 1 {
					row := result.Items[0]
					ok = row["task_id"] == ev.TaskID && row["run_id"] == ev.RunID
					switch view {
					case "routing":
						ok = ok && row["event_id"] == ev.ID && row["kind"] == string(ev.Kind)
					case "wake":
						ok = ok && row["request_id"] == "wake-"+ev.ID && row["receipt_state"] == string(ProjectInboxProcessed)
					case "tasks":
						ok = ok && row["eligible"] == true
					}
				}
				if !ok {
					return RouterAgentResult{}, fmt.Errorf("%s for %s/%s: %s", view, ev.TaskID, ev.RunID, out)
				}
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "checked"}, nil
	}
	msg := f.postMessage(t, "inspect", "check both")
	if _, err := f.svc.RunProjectDialogTurn(t.Context(), msg, 10*time.Second); err != nil || !called {
		t.Fatalf("inspect: called=%v err=%v", called, err)
	}
}

func multitaskWakePair(t *testing.T) (*lcWakeRouteFixture, string, string) {
	t.Helper()
	f := lcNewWakeRouteFixture(t)
	create := func(name string) string {
		t.Helper()
		d, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Name: name, Input: "work"})
		if err != nil {
			t.Fatal(err)
		}
		id := d.Task.ID
		f.bindTask(id, 1)
		gen := lcControlToProject(t, f, id)
		pre, err := f.svc.BindProjectTask(f.ctx, f.root, id, gen, "operator")
		if err != nil || !pre.Pilot.Eligible || pre.Generation != 2 {
			t.Fatalf("bind %s: %+v %v", id, pre, err)
		}
		return id
	}
	a, b := create("A"), create("B")
	f.sweepOK()
	return f, a, b
}

func multitaskWait(t *testing.T, f *lcWakeRouteFixture, id string) string {
	t.Helper()
	rows := lcWakeProjectRows(t, f, id)
	if len(rows) != 1 || rows[0].project.Generation != 2 || rows[0].waitID == "" || rows[0].wakeID != "" {
		t.Fatalf("expected waiting task %s: %+v", id, rows)
	}
	return rows[0].waitID
}

func TestProjectRouterMultitaskInterruptionAndGeneration(t *testing.T) {
	f, a, b := multitaskWakePair(t)
	waitA, waitB := multitaskWait(t, f, a), multitaskWait(t, f, b)
	in := lcDeltaUser("只询问进度", "progress", "reply-progress", "project-main")
	in.RootID, in.Ref, in.OwnerID, in.Source = f.root, f.main.Ref, f.main.OwnerID, "workspace"
	msg, fresh, err := f.svc.PostProjectDialogMessage(f.ctx, in)
	if err != nil || !fresh {
		t.Fatalf("user input: %v %v", fresh, err)
	}
	f.process(projectDialogInboxRequestID(msg.ID))
	f.sweepOK()
	if waitA == waitB || multitaskWait(t, f, a) != waitA || multitaskWait(t, f, b) != waitB {
		t.Fatal("main dialogue replaced a task wait")
	}
	f.setTaskError(a, "A failure")
	f.sweepOK()
	reqA := f.requestFor(a)
	if reqA == "" || f.receipt(reqA).State != ProjectInboxReceived || f.requestFor(b) != "" {
		t.Fatal("wrong A delivery")
	}
	frozen := f.freeze(a, 2)
	if frozen.Generation != 3 || frozen.UnresolvedClaims != 1 {
		t.Fatalf("freeze: %+v", frozen)
	}
	if _, err = f.svc.ProjectPilotRevoke(f.ctx, f.root, a, 2); !errors.Is(err, ErrProjectCutoverGenerationConflict) {
		t.Fatalf("stale revoke: %v", err)
	}
	f.setTaskError(b, "B failure")
	f.sweepOK()
	reqB := f.requestFor(b)
	if reqB == "" || reqB == reqA || f.receipt(reqB).State != ProjectInboxReceived || f.receipt(reqA).State != ProjectInboxReceived {
		t.Fatal("B did not reach its own inbox receipt during A freeze")
	}
	f.process(reqB)
	if f.receipt(reqA).State != ProjectInboxProcessed {
		f.process(reqA)
	}
	f.advance(time.Minute)
	f.sweepOK()
	for id, req := range map[string]string{a: reqA, b: reqB} {
		c, ok := f.claimFor(id, req)
		if !ok || c.gen != 2 || c.state != ProjectCutoverClaimResolved || len(f.claims(id)) != 1 || f.receipt(req).State != ProjectInboxProcessed {
			t.Fatalf("claim %s: %+v", id, c)
		}
	}
	if len(lcWakeProjectRows(t, f, a)) != 0 || multitaskWait(t, f, b) == waitB || len(f.extern) != 0 || f.agent.calls.Load() != 3 {
		t.Fatal("frozen wait rearmed, B not rearmed, or duplicate delivery")
	}
	t.Logf("A=%s wait=%s request=%s generation=2->3 B=%s wait=%s request=%s generation=2", a, waitA, reqA, b, waitB, reqB)
}

func TestProjectRouterMultitaskArchive(t *testing.T) {
	f, a, b := multitaskWakePair(t)
	waitA, waitB := multitaskWait(t, f, a), multitaskWait(t, f, b)
	// Simulate task completion between sweeps, then use the regular archive entry.
	if err := f.e.store.UpdateTaskStatus(f.ctx, a, StatusSuccess, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ArchiveTask(f.ctx, ArchiveTaskInput{RootID: f.root, TaskID: a, Archived: true}); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.sweepOK()
	pa, err := f.svc.ProjectPilotPreflight(f.ctx, f.root, a)
	if err != nil || pa.ExplicitPilot || pa.Pilot.Eligible {
		t.Fatalf("archived registration: %+v %v", pa, err)
	}
	pb, err := f.svc.ProjectPilotPreflight(f.ctx, f.root, b)
	if err != nil || !pb.Pilot.Eligible || pb.Generation != 2 || multitaskWait(t, f, b) != waitB {
		t.Fatalf("sibling after archive: %+v %v", pb, err)
	}
	f.setTaskError(b, "after archive")
	f.sweepOK()
	req := f.requestFor(b)
	if req == "" || f.requestFor(a) != "" || len(f.messages()) != 1 {
		t.Fatal("wrong delivery after archive")
	}
	f.process(req)
	f.advance(time.Minute)
	f.sweepOK()
	if c, ok := f.claimFor(b, req); !ok || c.state != ProjectCutoverClaimResolved || len(f.claims(a)) != 0 || len(f.extern) != 0 {
		t.Fatalf("archive leaked: %+v", c)
	}
	t.Logf("A=%s archived wait=%s B=%s wait=%s request=%s", a, waitA, b, waitB, req)
	t.Run("release_archived_wait", func(t *testing.T) {
		rows := lcWakeProjectRows(t, f, a)
		if len(rows) == 0 {
			return
		}
		w, err := f.e.store.ProjectWait().GetWait(f.ctx, rows[0].waitID)
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("archived A still has %d active project waits: wait=%s status=%s paused=%t", len(rows), w.WaitID, w.Status, w.Paused)
	})
}

// Keep the same generation-2 request across archive and reopen. Freezing
// before archive is the control for the existing receipt drain path.
func TestProjectRouterMultitaskArchiveInFlight(t *testing.T) {
	for _, phase := range []string{"active", "frozen"} {
		t.Run(phase, func(t *testing.T) {
			f, a, b := multitaskWakePair(t)
			waitA, waitB := multitaskWait(t, f, a), multitaskWait(t, f, b)
			if err := f.e.store.UpdateTaskStatus(f.ctx, a, StatusSuccess, true); err != nil {
				t.Fatal(err)
			}
			f.sweepOK()
			req := f.requestFor(a)
			if req == "" || f.receipt(req).State != ProjectInboxReceived {
				t.Fatal("missing A completion before archive")
			}
			if phase == "frozen" {
				if st := f.freeze(a, 2); st.Generation != 3 || st.UnresolvedClaims != 1 {
					t.Fatalf("freeze: %+v", st)
				}
			}
			input := ArchiveTaskInput{RootID: f.root, TaskID: a, Archived: true}
			first, err := f.svc.ArchiveTask(f.ctx, input)
			if err != nil || first.Task.ArchivedAt == "" {
				t.Fatalf("first archive: %v", err)
			}
			f.restart()
			again, err := f.svc.ArchiveTask(f.ctx, input)
			if err != nil || again.Task.ArchivedAt != first.Task.ArchivedAt {
				t.Fatalf("archive replay: %q -> %q, %v", first.Task.ArchivedAt, again.Task.ArchivedAt, err)
			}
			events, err := f.e.store.ListEvents(f.ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			var archived []string
			for _, ev := range events {
				if ev.Type == "archived" {
					archived = append(archived, ev.ID)
				}
			}
			if len(archived) != 1 {
				t.Fatalf("archive events: %v", archived)
			}
			f.advance(time.Minute)
			f.sweepOK()
			claim, ok := f.claimFor(a, req)
			rows := lcWakeProjectRows(t, f, a)
			if !ok || claim.gen != 2 || claim.state != ProjectCutoverClaimClaimed ||
				len(rows) != 1 || rows[0].waitID != waitA || rows[0].request != req ||
				f.receipt(req).State != ProjectInboxReceived || multitaskWait(t, f, b) != waitB {
				t.Fatalf("lost in-flight request: claim=%+v rows=%+v", claim, rows)
			}

			// Only now let the main dialogue process the original delivery.
			f.process(req)
			receipt := f.receipt(req)
			f.restart()
			f.advance(time.Minute)
			f.sweepOK()
			if receipt.State != ProjectInboxProcessed || receipt.ProcessEvidence != projectTaskEventSkippedEvidence(strings.TrimPrefix(receipt.TurnID, "dialog:")) || f.agent.calls.Load() != 0 ||
				!reflect.DeepEqual(receipt, f.receipt(req)) || multitaskWait(t, f, b) != waitB {
				t.Fatal("late receipt lost or changed B's wait")
			}
			f.setTaskError(b, "B after late A")
			f.sweepOK()
			reqB := f.requestFor(b)
			if reqB == "" || reqB == req {
				t.Fatalf("B delivery: %q", reqB)
			}
			f.process(reqB)
			f.advance(time.Minute)
			f.sweepOK()
			if c, ok := f.claimFor(b, reqB); !ok || c.state != ProjectCutoverClaimResolved ||
				c.gen != 2 || multitaskWait(t, f, b) == waitB || len(f.messages()) != 2 ||
				f.agent.calls.Load() != 1 || len(f.extern) != 0 {
				t.Fatalf("B settlement or duplicate delivery: %+v", c)
			}
			claim, ok = f.claimFor(a, req)
			wakes := f.wakes(a)
			active := lcWakeProjectRows(t, f, a)
			t.Logf("A=%s archive=%s wait=%s request=%s receipt=%s generation=%d claim=%s wakes=%+v active=%d B=%s request=%s",
				a, archived[0], waitA, req, receipt.State, claim.gen, claim.state, wakes, len(active), b, reqB)
			if !ok || claim.gen != 2 || claim.state != ProjectCutoverClaimResolved ||
				len(f.claims(a)) != 1 || len(wakes) != 1 || wakes[0].request != req ||
				wakes[0].status != "done" || len(active) != 0 {
				t.Error("processed A receipt did not settle its original generation-2 claim and wake")
			}
		})
	}
}
