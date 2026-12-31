package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestProjectActionEnforcesQueuedWorkflowChoice(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	if _, err := local.CreateDraft(ctx, "chosen", "", "tester", wfDef(wfNode("chosen-node", NodeKindAgent))); err != nil {
		t.Fatal(err)
	}
	if _, err := local.CreateDraft(ctx, "other", "", "tester", wfDef(wfNode("other-node", NodeKindAgent))); err != nil {
		t.Fatal(err)
	}
	chosen, _, err := f.service.draftVersion(ctx, "chosen:draft-r1")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := f.service.draftVersion(ctx, "other:draft-r1")
	if err != nil {
		t.Fatal(err)
	}
	ref := chosen.Version
	msg, _, err := f.service.PostTaskMessage(ctx, TaskMessageInput{RootID: f.root.ID, TaskID: "task-1", Body: "work", WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: &ref, ProjectWorkflowSnapshot: &chosen, Defer: true})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkProjectActionSelection(ctx, f.tasks, f.service, task, chosen); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("deferred action: %v", err)
	}
	if _, err = f.tasks.MessageQueue().ClearMessageDeferred(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := local.UpdateDraft(ctx, "chosen", "r1", "tester", wfDef(wfNode("new-draft", NodeKindAgent))); err != nil {
		t.Fatal(err)
	}
	pinned, err := projectQueuedWorkflowSnapshot(ctx, f.tasks, task.ID, ref, chosen.WorkflowID)
	if err != nil || pinned == nil || WorkflowGraphHash(pinned.Graph) != WorkflowGraphHash(chosen.Graph) {
		t.Fatalf("pinned snapshot=%+v err=%v", pinned, err)
	}
	if err := checkProjectActionSelection(ctx, f.tasks, f.service, task, other); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("wrong workflow: %v", err)
	}
	if err := checkProjectActionSelection(ctx, f.tasks, f.service, task, chosen); err != nil {
		t.Fatalf("chosen version: %v", err)
	}
	altered := chosen
	altered.Graph = wfDef(wfNode("changed-node", NodeKindAgent))
	if err := checkProjectActionSelection(ctx, f.tasks, f.service, task, altered); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("altered graph: %v", err)
	}
}

func TestProjectActionRejectsWorkflowDisabledInstruction(t *testing.T) {
	ctx := context.Background()
	f, _ := setupLocalDraftActivityService(t)
	msg, _, err := f.service.PostTaskMessage(ctx, TaskMessageInput{RootID: f.root.ID, TaskID: "task-1", Body: "direct only", WorkflowChoice: CommentWorkflowChoiceDisabled, Defer: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.tasks.MessageQueue().ClearMessageDeferred(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if err = checkProjectActionSelection(ctx, f.tasks, f.service, task, WorkflowVersion{}); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("disabled instruction allowed workflow: %v", err)
	}
}

func TestProjectWorkflowSnapshotRemainsPinnedAfterDraftEdit(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	if _, err := local.CreateDraft(ctx, "pinned", "", "tester", wfDef(wfNode("v1", NodeKindAgent))); err != nil {
		t.Fatal(err)
	}
	selected, _, err := f.service.draftVersion(ctx, "pinned:draft-r1")
	if err != nil {
		t.Fatal(err)
	}
	ref := selected.Version
	msg, _, err := f.service.PostTaskMessage(ctx, TaskMessageInput{RootID: f.root.ID, TaskID: "task-1", Body: "work", WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: &ref, ProjectWorkflowSnapshot: &selected, Defer: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.tasks.MessageQueue().ClearMessageDeferred(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = local.UpdateDraft(ctx, "pinned", "r1", "tester", wfDef(wfNode("v2", NodeKindAgent))); err != nil {
		t.Fatal(err)
	}
	pinned, err := projectQueuedWorkflowSnapshot(ctx, f.tasks, "task-1", ref, "pinned")
	if err != nil || pinned == nil || WorkflowGraphHash(pinned.Graph) != WorkflowGraphHash(selected.Graph) {
		t.Fatalf("snapshot=%+v err=%v", pinned, err)
	}
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if err = checkProjectActionSelection(ctx, f.tasks, f.service, task, *pinned); err != nil {
		t.Fatal(err)
	}
}

func TestProjectActionRejectsMissingInitialQueuedInstruction(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := false
	detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Input: "do later", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.e.store.MessageQueue().ListPending(f.ctx, detail.Task.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if _, err = f.e.store.db.ExecContext(f.ctx, `DELETE FROM message_queue WHERE id=?`, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	act, err := f.svc.ActivityServiceForRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err = checkProjectActionSelection(f.ctx, f.e.store, act, detail.Task, WorkflowVersion{}); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("missing initial message: %v", err)
	}
}

func TestProjectSelectedWorkflowRemainsConstrainedAfterDelivery(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := true
	chosen := WorkflowVersion{WorkflowID: "selected", Version: "selected:v1", Graph: wfDef(wfNode("selected-node", NodeKindNotify))}
	detail, err := f.svc.CreateProjectTask(f.ctx, CreateTaskInput{RootID: f.root, Input: "selected work", StartImmediately: &start, WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: chosen.Version, ProjectWorkflowSnapshot: &chosen})
	if err != nil {
		t.Fatal(err)
	}
	id := detail.Task.ID
	f.bindTask(id, 1)
	frozen := f.freeze(id, 0)
	owned := f.switchProject(id, frozen.Generation)
	if _, err = f.svc.BindProjectTask(f.ctx, f.root, id, owned.Generation, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunNow(f.ctx, MoveInput{RootID: f.root, TaskID: id}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, func() bool { return len(f.messages()) == 1 })
	f.process(projectDialogInboxRequestID(f.messages()[0].ID))
	rows, err := f.e.store.MessageQueue().ListPending(f.ctx, id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if err = f.rs.forwardOneProjectInstruction(f.ctx, f.e.store, rows[0]); err != nil {
		t.Fatal(err)
	}
	rows, err = f.e.store.MessageQueue().ListPending(f.ctx, id)
	if err != nil || len(rows) != 0 {
		t.Fatalf("queue not consumed: %+v err=%v", rows, err)
	}
	act, err := f.svc.ActivityServiceForRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err = checkProjectActionSelection(f.ctx, f.e.store, act, detail.Task, chosen); err != nil {
		t.Fatalf("selected rejected: %v", err)
	}
	// A later generic instruction cannot erase the first fixed selection.
	later, _, err := act.PostTaskMessage(f.ctx, TaskMessageInput{RootID: f.root, TaskID: id, Body: "also report status", Defer: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.store.MessageQueue().ClearMessageDeferred(f.ctx, later.ID); err != nil {
		t.Fatal(err)
	}
	if err = checkProjectActionSelection(f.ctx, f.e.store, act, detail.Task, chosen); err != nil {
		t.Fatalf("later instruction displaced selected workflow: %v", err)
	}
	wrong := chosen
	wrong.Graph = wfDef(wfNode("other-node", NodeKindNotify))
	if err = checkProjectActionSelection(f.ctx, f.e.store, act, detail.Task, wrong); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("wrong workflow accepted: %v", err)
	}
	pinned, err := projectQueuedWorkflowSnapshot(f.ctx, f.e.store, id, chosen.Version, chosen.WorkflowID)
	if err != nil || pinned == nil || WorkflowGraphHash(pinned.Graph) != WorkflowGraphHash(chosen.Graph) {
		t.Fatalf("snapshot=%+v err=%v", pinned, err)
	}
}

func TestProjectActionDirectRealLaunch(t *testing.T) {
	for _, agent := range []string{"", "codex"} {
		t.Run("agent-"+agent, func(t *testing.T) {
			var first lcActionToolReply
			var toolErr error
			fx := newLCActionFixture(t, func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				tool := lcActionToolFor(t, req)
				first, toolErr = lcInvokeActionTool(ctx, tool, map[string]any{"task_id": fx.tasks["task-a"], "action_seq": 0, "version_id": WorkflowBuiltInID})
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			})
			ctx := t.Context()
			id := fx.tasks["task-a"]
			state, err := fx.store.ProjectCutover().ResolveTask(ctx, fx.rootID, id)
			must(t, err, "task")
			frozen, err := fx.store.ProjectCutover().Freeze(ctx, ProjectCutoverRequest{RootID: fx.rootID, TaskID: id, Binding: state.Binding, ExpectedGeneration: state.Generation})
			must(t, err, "freeze")
			_, err = fx.store.ProjectCutover().SwitchToProject(ctx, ProjectCutoverRequest{RootID: fx.rootID, TaskID: id, Binding: frozen.Binding, ExpectedGeneration: frozen.Generation})
			must(t, err, "take over")
			act, err := fx.svc.ActivityServiceForRoot(fx.rootID)
			must(t, err, "service")
			worker := newRuntimeRunner(-1)
			fx.svc.SetWorkflowNodeRunner(worker)
			input := TaskMessageInput{RootID: fx.rootID, TaskID: id, Body: "please inspect {input}", WorkflowChoice: CommentWorkflowChoiceDisabled, Defer: true, Agent: agent}
			if agent != "" {
				input.Model = "gpt-6.3-astra"
				input.Effort = "high"
			}
			msg, _, err := act.PostTaskMessage(ctx, input)
			must(t, err, "queue")
			_, err = fx.store.MessageQueue().ClearMessageDeferred(ctx, msg.ID)
			must(t, err, "start")
			must(t, lcRunActionTurn(t, fx, &ProjectActionTurnOptions{}), "turn")
			if toolErr != nil || !first.Started {
				t.Fatalf("launch=%+v err=%v", first, toolErr)
			}
			must(t, fx.svc.WaitActivityTurnsIdle(ctx), "turns")
			waitForCondition(t, func() bool { return worker.calls() > 0 })
			if worker.calls() != 1 {
				t.Fatalf("unexpected runs: %d", worker.calls())
			}
			run, err := fx.store.RunflowByID(ctx, first.RunID)
			must(t, err, "run")
			if run.WorkflowID != WorkflowBuiltInID || len(run.Graph.Nodes) != 1 || run.GraphHash != first.GraphDigest || run.Graph.Nodes[0].Params["prompt"] != input.Body {
				t.Fatalf("run=%+v", run)
			}
			if agent != "" && (run.Graph.Nodes[0].Params["agent"] != agent || run.Graph.Nodes[0].Params["model"] != input.Model || run.Graph.Nodes[0].Params["effort"] != input.Effort) {
				t.Fatalf("profile=%+v", run.Graph.Nodes[0].Params)
			}
		})
	}
}

func TestProjectDirectSelectionSurvivesHandoff(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	start := false
	in := CreateTaskInput{RootID: f.root, Input: "  exact request  ", WorkflowChoice: CommentWorkflowChoiceDisabled, Agent: "codex", Model: "gpt-6.3-astra", Effort: "high", StartImmediately: &start}
	d, err := f.svc.CreateProjectTask(f.ctx, in)
	must(t, err, "task")
	id := d.Task.ID
	f.bindTask(id, 1)
	frozen := f.freeze(id, 0)
	owned := f.switchProject(id, frozen.Generation)
	_, err = f.svc.BindProjectTask(f.ctx, f.root, id, owned.Generation, "operator")
	must(t, err, "bind")
	f.sweepOK()
	if len(f.messages()) != 0 {
		t.Fatal("premature release")
	}
	_, err = f.svc.RunNow(f.ctx, MoveInput{RootID: f.root, TaskID: id})
	must(t, err, "start")
	waitForCondition(t, func() bool { return len(f.messages()) == 1 })
	msg := f.messages()[0]
	env, _, err := f.svc.ProjectDialogTurnPrompt(f.ctx, msg)
	must(t, err, "prompt")
	if env.RawInput != in.Input || !strings.Contains(env.CurrentScene, WorkflowBuiltInID) || !strings.Contains(env.CurrentScene, in.Model) {
		t.Fatalf("prompt %q %q", env.RawInput, env.CurrentScene)
	}
	f.process(projectDialogInboxRequestID(msg.ID))
	rows, err := f.e.store.MessageQueue().ListPending(f.ctx, id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("queue %v %v", rows, err)
	}
	must(t, f.rs.forwardOneProjectInstruction(f.ctx, f.e.store, rows[0]), "consume")
	act, err := f.svc.ActivityServiceForRoot(f.root)
	must(t, err, "activity")
	chosen, err := projectQueuedWorkflowSnapshot(f.ctx, f.e.store, id, WorkflowBuiltInID, "")
	if err != nil || chosen == nil {
		t.Fatalf("snapshot %v %v", chosen, err)
	}
	must(t, checkProjectActionSelection(f.ctx, f.e.store, act, d.Task, *chosen), "direct")
	chosen.Graph.Nodes[0].Params["agent"] = "claude"
	if err = checkProjectActionSelection(f.ctx, f.e.store, act, d.Task, *chosen); err == nil {
		t.Fatal("changed agent accepted")
	}
}
