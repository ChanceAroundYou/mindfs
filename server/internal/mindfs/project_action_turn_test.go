package mindfs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func lcActionRunInput(fx *lcActionFixture, opts *ProjectActionTurnOptions) ProjectContextRunInput {
	return ProjectContextRunInput{
		RootID: fx.rootID, Ref: fx.ref, ContextKey: ProjectMainContextKey,
		Prompt: "run project action", PromptHash: "lc-action",
		Timeout: 5 * time.Second, ProjectAction: opts,
	}
}

func lcRunActionTurn(t *testing.T, fx *lcActionFixture, opts *ProjectActionTurnOptions) error {
	t.Helper()
	_, err := fx.rs.RunProjectContextTurn(context.Background(), lcActionRunInput(fx, opts))
	return err
}

func TestLCProjectActionSubmitIntegration(t *testing.T) {
	t.Run("blocked turn starts action, returns run id, and supports later tools and replay", func(t *testing.T) {
		firstDone := make(chan lcActionToolReply, 1)
		firstErr := make(chan error, 1)
		proceed := make(chan struct{})
		var replay lcActionToolReply
		var replayErr, diffErr, secondErr error
		var second lcActionToolReply
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				firstErr <- err
				return RouterAgentResult{}, err
			}
			r1, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "graph-a"))
			if err != nil {
				firstErr <- err
				return RouterAgentResult{}, err
			}
			firstDone <- r1
			<-proceed
			second, secondErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(1, fx.tasks["task-b"], "graph-b"))
			replay, replayErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "graph-a"))
			_, diffErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "different-graph"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		outCh := make(chan error, 1)
		go func() { outCh <- lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}) }()
		var first lcActionToolReply
		select {
		case first = <-firstDone:
		case err := <-firstErr:
			t.Fatalf("first tool call: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("first tool call did not return while turn was blocked")
		}
		select {
		case err := <-outCh:
			t.Fatalf("turn ended before model was released: %v", err)
		default:
		}
		executed, _, fakeRun := fx.exec.audit(first.ActionID)
		if !first.Recorded || !first.Started || first.State != string(ProjectActionSubmitStarted) || first.RunID == "" {
			t.Fatalf("first tool reply = %+v, want recorded+started with run id", first)
		}
		if first.RunID != fakeRun || executed != 1 {
			t.Fatalf("while blocked: run=%q execute=%d, want run=%q execute=1", first.RunID, executed, fakeRun)
		}
		_, initialLookups, _ := fx.exec.audit(first.ActionID)
		close(proceed)
		select {
		case err := <-outCh:
			if err != nil {
				t.Fatalf("turn error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("turn did not finish after release")
		}
		if secondErr != nil || !second.Started || second.RunID == "" || second.RunID == first.RunID {
			t.Fatalf("second call reply=%+v err=%v, want distinct started run", second, secondErr)
		}
		execA, lookupA, _ := fx.exec.audit(first.ActionID)
		execB, _, _ := fx.exec.audit(second.ActionID)
		if execA != 1 || execB != 1 || fx.exec.executedTotal() != 2 {
			t.Fatalf("side effects: A=%d B=%d total=%d, want 1/1/2", execA, execB, fx.exec.executedTotal())
		}
		if lookupA <= initialLookups {
			t.Fatalf("replay lookup count=%d, want > initial %d", lookupA, initialLookups)
		}
		if replayErr != nil || replay.ActionID != first.ActionID || replay.RunID != first.RunID || !replay.Started {
			t.Fatalf("same-number replay=%+v err=%v, want original run %q", replay, replayErr, first.RunID)
		}
		if diffErr == nil || !errors.Is(diffErr, ErrProjectActionSubmitConflict) {
			t.Fatalf("different graph same number error=%v, want conflict", diffErr)
		}
		if fx.exec.executedTotal() != 2 {
			t.Fatalf("replay/diff changed execution count to %d", fx.exec.executedTotal())
		}
	})

	t.Run("confirmed stop after precheck rejects before execute", func(t *testing.T) {
		var toolErr error
		var stopErr error
		var once sync.Once
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool := lcActionToolFor(t, req)
			_, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "revoked"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		fx.exec.lookupHook = func(ctx context.Context, actionID string) (ProjectActionExecutionEvidence, bool, error) {
			once.Do(func() {
				own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
				_, stopErr = own.RequestProjectStop(ctx, fx.ref, ProjectStopRequest{
					RequestID: "stop-after-precheck", ActionID: actionID,
					TargetNodeID: fx.ref.NodeID, TargetRootID: fx.ref.RootID, Reachable: true,
				})
			})
			return ProjectActionExecutionEvidence{}, false, stopErr
		}
		if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
			t.Fatalf("turn error: %v", err)
		}
		if stopErr != nil {
			t.Fatalf("insert confirmed stop: %v", stopErr)
		}
		if !errors.Is(toolErr, ErrProjectActionSubmitRevoked) {
			t.Fatalf("tool error=%v, want ErrProjectActionSubmitRevoked", toolErr)
		}
		if fx.exec.executedTotal() != 0 {
			t.Fatalf("execute count=%d, want 0", fx.exec.executedTotal())
		}
	})

	t.Run("unsatisfied dependency rejects without execute", func(t *testing.T) {
		var toolErr error
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool := lcActionToolFor(t, req)
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "needs-dep")
			args["depends_on"] = []string{"pact-missing-dependency"}
			_, toolErr = lcInvokeActionTool(ctx, tool, args)
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
			t.Fatalf("turn error: %v", err)
		}
		if !errors.Is(toolErr, ErrProjectActionSubmitDependency) {
			t.Fatalf("tool error=%v, want dependency rejection", toolErr)
		}
		if fx.exec.executedTotal() != 0 {
			t.Fatalf("execute count=%d, want 0", fx.exec.executedTotal())
		}
	})

	t.Run("stale project binding rejects without execute", func(t *testing.T) {
		var toolErr error
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool := lcActionToolFor(t, req)
			rebound := fx.ref
			rebound.Revision++
			if _, err := fx.rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
				RootID: fx.rootID, Ref: rebound, ContextKey: ProjectMainContextKey,
				OwnerID: ProjectMainContextKey,
			}); err != nil {
				toolErr = err
				return RouterAgentResult{}, nil
			}
			_, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "stale-binding"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
			t.Fatalf("turn error: %v", err)
		}
		if toolErr == nil || !strings.Contains(toolErr.Error(), "binding") {
			t.Fatalf("tool error=%v, want binding rejection", toolErr)
		}
		if fx.exec.executedTotal() != 0 {
			t.Fatalf("execute count=%d, want 0", fx.exec.executedTotal())
		}
	})

	t.Run("stale decision version rejects without execute", func(t *testing.T) {
		var toolErr error
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool := lcActionToolFor(t, req)
			own := NewProjectOwnership(fx.store, fx.ref.NodeID, nil)
			if _, err := own.WriteProjectDecision(ctx, fx.ref, ProjectDecisionWrite{
				RequestID: "lc-external", DecisionID: "lc-external", ExpectedVersion: 0,
				Kind: "external", PayloadJSON: "{}",
			}); err != nil {
				toolErr = err
				return RouterAgentResult{}, nil
			}
			_, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "stale-version"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
			t.Fatalf("turn error: %v", err)
		}
		if !errors.Is(toolErr, ErrProjectContextAuthVersionStale) {
			t.Fatalf("tool error=%v, want stale decision version", toolErr)
		}
		if fx.exec.executedTotal() != 0 {
			t.Fatalf("execute count=%d, want 0", fx.exec.executedTotal())
		}
	})

	t.Run("missing lookup evidence after started receipt is unknown and not retried", func(t *testing.T) {
		var toolErr error
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool := lcActionToolFor(t, req)
			_, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "no-lookup"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		fx.exec.lookupAbsent = true
		if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
			t.Fatalf("turn error: %v", err)
		}
		if !errors.Is(toolErr, ErrProjectActionSubmitUnknown) {
			t.Fatalf("tool error=%v, want unknown", toolErr)
		}
		if fx.exec.executedTotal() != 1 {
			t.Fatalf("execute count=%d, want 1 (no retry)", fx.exec.executedTotal())
		}
	})

	t.Run("lost execute receipt is reconciled by read-only lookup", func(t *testing.T) {
		var reply lcActionToolReply
		var toolErr error
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool := lcActionToolFor(t, req)
			reply, toolErr = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "lost-receipt"))
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		fx.exec.loseReceipt = true
		if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
			t.Fatalf("turn error: %v", err)
		}
		if toolErr != nil || !reply.Started || reply.RunID == "" {
			t.Fatalf("reply=%+v err=%v, want started via lookup", reply, toolErr)
		}
		executed, lookedUp, runID := fx.exec.audit(reply.ActionID)
		if executed != 1 || lookedUp == 0 || runID != reply.RunID {
			t.Fatalf("audit executed=%d lookup=%d run=%q replyRun=%q", executed, lookedUp, runID, reply.RunID)
		}
	})

	t.Run("two concurrent independent actions both start", func(t *testing.T) {
		var results [2]lcActionToolReply
		var errs [2]error
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool, err := lcFindActionTool(req)
			if err != nil {
				return RouterAgentResult{}, err
			}
			args := []map[string]any{
				lcNotifyActionArgs(0, fx.tasks["task-a"], "parallel-a"),
				lcNotifyActionArgs(1, fx.tasks["task-b"], "parallel-b"),
			}
			var wg sync.WaitGroup
			for i := range args {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					results[i], errs[i] = lcInvokeActionTool(ctx, tool, args[i])
				}(i)
			}
			wg.Wait()
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		fx.exec.blockEntered = make(chan string, 2)
		fx.exec.blockRelease = make(chan struct{})
		outCh := make(chan error, 1)
		go func() { outCh <- lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}) }()
		for i := 0; i < 2; i++ {
			select {
			case <-fx.exec.blockEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("independent actions did not reach executor concurrently")
			}
		}
		close(fx.exec.blockRelease)
		select {
		case err := <-outCh:
			if err != nil {
				t.Fatalf("turn error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("turn did not finish")
		}
		for i := range results {
			if errs[i] != nil || !results[i].Started || results[i].RunID == "" {
				t.Fatalf("action %d reply=%+v err=%v", i, results[i], errs[i])
			}
		}
		if results[0].ActionID == results[1].ActionID || results[0].RunID == results[1].RunID {
			t.Fatalf("parallel actions collided: %+v / %+v", results[0], results[1])
		}
		if fx.exec.executedTotal() != 2 {
			t.Fatalf("execute total=%d, want 2", fx.exec.executedTotal())
		}
	})

	t.Run("production adapter starts real runflow and lookup is read-only", func(t *testing.T) {
		var first, replay lcActionToolReply
		var toolErr, replayErr error
		script := func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			tool := lcActionToolFor(t, req)
			args := lcNotifyActionArgs(0, fx.tasks["task-a"], "actual-runflow")
			first, toolErr = lcInvokeActionTool(ctx, tool, args)
			if toolErr == nil {
				replay, replayErr = lcInvokeActionTool(ctx, tool, args)
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
		}
		fx := newLCActionFixture(t, script)
		ctx := context.Background()
		taskID := fx.tasks["task-a"]
		initial, err := fx.store.ProjectCutover().ResolveTask(ctx, fx.rootID, taskID)
		if err != nil {
			t.Fatalf("resolve cutover ownership: %v", err)
		}
		if !initial.Recorded {
			frozen, err := fx.store.ProjectCutover().Freeze(ctx, ProjectCutoverRequest{
				RootID: fx.rootID, TaskID: taskID, Binding: initial.Binding,
				ExpectedGeneration: initial.Generation,
			})
			if err != nil {
				t.Fatalf("freeze task ownership: %v", err)
			}
			if _, err := fx.store.ProjectCutover().SwitchToProject(ctx, ProjectCutoverRequest{
				RootID: fx.rootID, TaskID: taskID, Binding: frozen.Binding,
				ExpectedGeneration: frozen.Generation,
			}); err != nil {
				t.Fatalf("switch task ownership to project: %v", err)
			}
		}
		if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{}); err != nil {
			t.Fatalf("turn error: %v", err)
		}
		if toolErr != nil || !first.Started || first.RunID == "" {
			t.Fatalf("first reply=%+v err=%v", first, toolErr)
		}
		if replayErr != nil || replay.RunID != first.RunID {
			t.Fatalf("replay reply=%+v err=%v, want run %q", replay, replayErr, first.RunID)
		}
		run, err := fx.store.RunflowByID(ctx, first.RunID)
		if err != nil {
			t.Fatalf("RunflowByID(%s): %v", first.RunID, err)
		}
		if run.TaskID != fx.tasks["task-a"] || run.GraphHash != first.GraphDigest {
			t.Fatalf("run=%+v, want task-a with frozen graph hash %q", run, first.GraphDigest)
		}
		effect, err := NewRouterStore(fx.store.db).RouteLaunchEffect(ctx, first.ActionID, 0)
		if err != nil || !effect.Started || effect.RunID != first.RunID {
			t.Fatalf("launch effect=%+v err=%v, want started run %q", effect, err, first.RunID)
		}
		exec, err := newProjectRunflowActionExecutor(fx.svc, fx.store, fx.rootID)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}
		action, _, err := normalizeProjectActionSubmitRequest(ProjectActionSubmitRequest{
			RootID: fx.rootID, ProjectID: fx.ref.ProjectID, ContextKey: ProjectMainContextKey,
			DecisionID: first.DecisionID, ActionSeq: 0, TaskID: fx.tasks["task-a"],
			GraphDigest: first.GraphDigest, ExpectedVersion: first.DecisionVer,
			BindingGeneration: fx.ref.Revision,
		})
		if err != nil {
			t.Fatalf("normalize action: %v", err)
		}
		again, err := exec.Execute(ctx, action)
		if err != nil || again.RunID != first.RunID {
			t.Fatalf("idempotent Execute receipt=%+v err=%v, want run %q", again, err, first.RunID)
		}
		ev, err := exec.Lookup(ctx, first.ActionID)
		if err != nil || ev.State != ProjectActionExecutionStarted || ev.RunID != first.RunID {
			t.Fatalf("Lookup evidence=%+v err=%v, want started run %q", ev, err, first.RunID)
		}
		runs, err := fx.store.ListRunflowsForTask(ctx, fx.tasks["task-a"])
		if err != nil || len(runs) != 1 {
			t.Fatalf("runflows for task=%d err=%v, want 1", len(runs), err)
		}
	})
}

func TestProjectActionDoesNotStartDeferredTask(t *testing.T) {
	var actionErr error
	fx := newLCActionFixture(t, func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		_, actionErr = lcInvokeActionTool(ctx, lcActionToolFor(t, req), lcNotifyActionArgs(0, fx.tasks["task-a"], "should-wait"))
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	activity, err := fx.svc.ActivityServiceForRoot(fx.rootID)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = activity.PostTaskMessage(context.Background(), TaskMessageInput{RootID: fx.rootID, TaskID: fx.tasks["task-a"], Body: "run later", Defer: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
		t.Fatal(err)
	}
	if actionErr == nil {
		t.Fatal("started a workflow before the user released the queued message")
	}
	if fx.exec.executedTotal() != 0 {
		t.Fatalf("executions=%d", fx.exec.executedTotal())
	}
}

func TestProjectActionStartsPinnedWorkflowAfterDraftChanges(t *testing.T) {
	var wrongErr, correctErr error
	fx := newLCActionFixture(t, func(fx *lcActionFixture, ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool := lcActionToolFor(t, req)
		_, wrongErr = lcInvokeActionTool(ctx, tool, map[string]any{"action_seq": 0, "task_id": fx.tasks["task-a"], "graph": wfDef(wfNode("other", NodeKindNotify))})
		_, correctErr = lcInvokeActionTool(ctx, tool, map[string]any{"action_seq": 0, "task_id": fx.tasks["task-a"], "version_id": "chosen:draft-r1"})
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	ctx := context.Background()
	act, err := fx.svc.ActivityServiceForRoot(fx.rootID)
	if err != nil {
		t.Fatal(err)
	}
	local := NewWorkflowStoreFile(t.TempDir(), "project-selected.json")
	if _, err = local.CreateDraft(ctx, "chosen", "", "tester", wfDef(wfNode("n", NodeKindNotify))); err != nil {
		t.Fatal(err)
	}
	act.SetWorkflowSources(local, nil)
	version, _, err := act.draftVersion(ctx, "chosen:draft-r1")
	if err != nil {
		t.Fatal(err)
	}
	ref := version.Version
	msg, _, err := act.PostTaskMessage(ctx, TaskMessageInput{RootID: fx.rootID, TaskID: fx.tasks["task-a"], Body: "selected", WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: &ref, ProjectWorkflowSnapshot: &version, Defer: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fx.store.MessageQueue().ClearMessageDeferred(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = local.UpdateDraft(ctx, "chosen", "r1", "tester", wfDef(wfNode("new", NodeKindNotify))); err != nil {
		t.Fatal(err)
	}
	if err := lcRunActionTurn(t, fx, &ProjectActionTurnOptions{Executor: fx.exec}); err != nil {
		t.Fatal(err)
	}
	if wrongErr == nil || correctErr != nil {
		t.Fatalf("wrong=%v correct=%v", wrongErr, correctErr)
	}
	if fx.exec.executedTotal() != 1 {
		t.Fatalf("executions=%d", fx.exec.executedTotal())
	}
}
