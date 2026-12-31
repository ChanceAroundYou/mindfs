package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func nonfileFixture(t *testing.T) (*Service, *TaskStore, Task, *Runflow, RunflowNode) {
	return nonfileFixtureWithGatePrompt(t, map[string]any{"prompt": projectNonfileGatePrompt})
}

func nonfileFixtureWithGatePrompt(t *testing.T, params map[string]any) (*Service, *TaskStore, Task, *Runflow, RunflowNode) {
	t.Helper()
	ctx := t.Context()
	gate := wfNode("gate", NodeKindHumanGate)
	gate.Params = params
	graph := wfDef(wfNode("build", NodeKindAgent), gate)
	graph.Completion = nodeDoneContract()
	graph.Edges = []WorkflowEdge{{From: "build", To: "gate"}}
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-nonfile", "run-nonfile", graph)
	node := RunflowNode{ID: runflowNodeID(run.ID, "build", "", 0), RunID: run.ID, NodeID: "build", Status: RunflowNodeSuccess, ExecutionGen: 1, Output: map[string]any{"summary": "The requested analysis is complete.", "outcome": "done"}, FinishedAt: time.Now().UTC().Add(-time.Minute)}
	nr := RunflowNode{ID: runflowNodeID(run.ID, "gate", "", 0), RunID: run.ID, NodeID: "gate", Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonAwaitingApproval}
	must(t, store.UpsertRunflowNode(ctx, node), "build")
	must(t, store.UpsertRunflowNode(ctx, nr), "gate")
	run.NodeOutputs = map[string]map[string]any{"build": node.Output}
	prompt, ok := projectNonfileGatePromptFor(gate)
	if !ok {
		prompt, _ = gate.Params["prompt"].(string)
	}
	must(t, svc.ensureWorkflowGatePendingAsk(ctx, store, run, gate, nr, prompt), "create gate")
	if len(projectNonfileCandidates(ctx, store, run.TaskID, run.ID)) != 0 {
		t.Fatal("pending gate accepted")
	}
	_, err := svc.AnswerWorkflowHumanGateApproval(ctx, store.root.ID, run.TaskID, workflowGatePendingAskID(nr.ID), true, "", publishTestUser)
	must(t, err, "approve gate")
	task, err := store.GetTask(ctx, run.TaskID)
	must(t, err, "task")
	run, err = store.RunflowByID(ctx, run.ID)
	must(t, err, "run")
	return svc, store, task, run, node
}

func TestProjectCloseoutNonfileGateSource(t *testing.T) {
	ctx := t.Context()
	_, store, task, run, node := nonfileFixture(t)
	refs := projectNonfileCandidates(ctx, store, task.ID, run.ID)
	if len(refs) != 1 || refs[0].NodeID != "build" || refs[0].Summary != "" {
		t.Fatalf("refs %+v", refs)
	}
	ref := refs[0].Reference
	if _, err := projectNonfileEvidence(ctx, store, task, nil, ref); err == nil {
		t.Fatal("nil run")
	}
	foreign := task
	foreign.ID = "other"
	if _, err := projectNonfileEvidence(ctx, store, foreign, run, ref); err == nil {
		t.Fatal("wrong task")
	}
	_, err := store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id=?", node.ID)
	must(t, err, "new generation")
	if _, err := projectNonfileEvidence(ctx, store, task, run, ref); err == nil {
		t.Fatal("expired evidence")
	}
}

func TestProjectNonfileGatePromptKeepsCustomExplanationAndAddsSafetySuffix(t *testing.T) {
	legacy, ok := projectNonfileGatePromptFor(WorkflowNode{Params: map[string]any{"prompt": projectNonfileGatePrompt}})
	if !ok || legacy != projectNonfileGatePrompt {
		t.Fatalf("legacy prompt changed: %q %t", legacy, ok)
	}
	custom := "请确认本任务的口头分析已经交付"
	got, ok := projectNonfileGatePromptFor(WorkflowNode{Params: map[string]any{"delivery_kind": "nonfile", "prompt": custom}})
	if !ok || got != custom+projectNonfileGateSuffix || !strings.Contains(got, "不包含代码或文件修改") {
		t.Fatalf("nonfile prompt=%q accepted=%t", got, ok)
	}
	if got, ok = projectNonfileGatePromptFor(WorkflowNode{Params: map[string]any{"delivery_kind": "nonfile"}}); ok || got != "" {
		t.Fatalf("missing custom explanation accepted: %q %t", got, ok)
	}
	wrongKind, ok := projectNonfileGatePromptFor(WorkflowNode{Params: map[string]any{"delivery_kind": "file", "prompt": custom}})
	if ok || wrongKind != "" {
		t.Fatalf("other delivery kind accepted: %q %t", wrongKind, ok)
	}
}

func TestProjectCloseoutStructuredNonfileGateUsesVisibleConfirmation(t *testing.T) {
	ctx := t.Context()
	custom := "请确认本任务的口头分析已经交付"
	want := custom + projectNonfileGateSuffix
	svc, store, task, run, _ := nonfileFixtureWithGatePrompt(t, map[string]any{"delivery_kind": "nonfile", "prompt": custom})
	ask, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, workflowGatePendingAskID(runflowNodeID(run.ID, "gate", "", 0)))
	must(t, err, "pending ask")
	if ask.ActionReason != want || ask.ActionSummary != "等待你确认："+want || ask.ActionPayload["prompt"] != want {
		t.Fatalf("visible confirmation did not preserve the explanation and suffix: %+v", ask)
	}
	refs := projectNonfileCandidates(ctx, store, task.ID, run.ID)
	if len(refs) != 1 {
		t.Fatalf("confirmed structured nonfile gate was not available: %+v", refs)
	}
	args := projectCloseoutArgs{TaskID: task.ID, RunID: run.ID, Items: []AcceptanceItemInput{{NodeID: "build", Text: "analysis", EvidenceClass: AcceptanceIndependentVerification, EvidenceRef: refs[0].Reference}}}
	if _, _, _, err := checkProjectCloseout(ctx, svc, store, task.RootID, "record_acceptance", args); err == nil {
		t.Fatal("structured user confirmation replaced independent review")
	}
}

func TestProjectNonfileReviewCloseout(t *testing.T) {
	for _, mode := range []string{"pass", "no_read", "changed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			svc, store, task, run, node := nonfileFixture(t)
			refs := projectNonfileCandidates(ctx, store, task.ID, run.ID)
			if len(refs) != 1 {
				t.Fatalf("missing refs, task status %s", task.Status)
			}
			args := projectCloseoutArgs{TaskID: task.ID, RunID: run.ID, Items: []AcceptanceItemInput{{NodeID: "build", Text: "analysis", EvidenceClass: AcceptanceIndependentVerification, EvidenceRef: refs[0].Reference}}}
			if _, _, _, err := checkProjectCloseout(ctx, svc, store, task.RootID, "record_acceptance", args); err == nil {
				t.Fatal("gate substituted for independent review")
			}
			sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
			svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
			stamp, err := projectExtraStamp(ctx, svc, store, "review", task, run, projectCloseoutArgs{Reviewer: &sel})
			must(t, err, "review stamp")
			var expected struct{ Baseline ProjectDeliveryBaseline }
			must(t, json.Unmarshal([]byte(stamp), &expected), "stamp")
			agent := &codexVerifierAgent{}
			agent.testTurn = func(req RouterAgentRequest) string {
				if !req.ReadOnly || len(req.Tools) != 2 || req.Tools[1].Name != "router_read_nonfile_delivery" || !strings.Contains(req.Prompt, refs[0].Reference) {
					t.Errorf("review scope")
					return ""
				}
				tool := req.Tools[1]
				if _, err := tool.Handler(ctx, json.RawMessage(`{"evidence_ref":"other"}`)); err == nil {
					t.Error("unknown evidence")
				}
				if mode != "no_read" {
					raw, _ := json.Marshal(map[string]string{"evidence_ref": refs[0].Reference})
					if out, err := tool.Handler(ctx, raw); err != nil || !strings.Contains(out, "requested analysis") {
						t.Errorf("read %v %s", err, out)
					}
				}
				if mode == "changed" {
					if _, err := store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE id=?", node.ID); err != nil {
						t.Error(err)
					}
				}
				return `{"verdict":"pass","findings":["analysis delivered"],"missing":[]}`
			}
			svc.SetRouterAgent(agent)
			must(t, svc.StartProjectDeliveryReview(ctx, task.RootID, task.ID, run.ID, "review-test", sel, expected.Baseline), "start review")
			deadline := time.Now().Add(5 * time.Second)
			for {
				review, err := svc.ProjectDeliveryReviewStatus(ctx, task.RootID, task.ID, run.ID)
				must(t, err, "review status")
				if review.Status != "running" {
					if (review.Status == "passed") != (mode == "pass") {
						t.Fatalf("review %s %s", review.Status, review.Error)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("review timeout")
				}
				time.Sleep(10 * time.Millisecond)
			}
			// Simulate the interval after SQLite publishes the verdict but before
			// the local reviewer releases its execution slot. The public status
			// must agree with the acceptance fence throughout this interval.
			key := task.RootID + "\x00review-test"
			runningProjectDeliveryReviews.Store(key, struct{}{})
			pending, statusErr := svc.ProjectDeliveryReviewStatus(ctx, task.RootID, task.ID, run.ID)
			runningProjectDeliveryReviews.Delete(key)
			if statusErr != nil || pending.Status != "running" {
				t.Fatalf("premature verdict %+v err=%v", pending, statusErr)
			}
			_, _, _, err = checkProjectCloseout(ctx, svc, store, task.RootID, "record_acceptance", args)
			if mode != "pass" {
				if err == nil {
					t.Fatal("invalid review accepted")
				}
				return
			}
			must(t, err, "record check")
			_, err = store.ReplaceAcceptanceItems(ctx, task.ID, run.ID, args.Items)
			must(t, err, "record evidence")
			args.Items = nil
			_, _, _, err = checkProjectCloseout(ctx, svc, store, task.RootID, "complete_task", args)
			must(t, err, "completion check")
			must(t, svc.applyCompleteTask(ctx, store, task, RouterDecision{ID: "project-complete", RootID: task.RootID, TaskID: task.ID}, RouterAction{Kind: RouterActionComplete, RunID: run.ID, Summary: "analysis delivered"}), "complete")
			latest, err := store.GetTask(ctx, task.ID)
			if err != nil || latest.Status != StatusSuccess {
				t.Fatalf("completion status=%v err=%v", latest.Status, err)
			}
		})
	}
}
