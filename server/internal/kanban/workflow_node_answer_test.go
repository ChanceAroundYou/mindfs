package kanban

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// answerRunner 记录每次节点回合看到的 prompt 与会话，用来证明「答复真的进了
// 下一次节点回合」，而不只是落了一行数据库。
type answerRunner struct {
	mu       sync.Mutex
	prompts  []string
	sessions []string
	outcomes []WorkflowNodeResult
}

func (r *answerRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	if key := strings.TrimSpace(exec.NodeRun.SessionKey); key != "" {
		return key, nil
	}
	return "wf-session:" + exec.NodeRun.ID, nil
}

func (r *answerRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.mu.Lock()
	i := len(r.prompts)
	r.prompts = append(r.prompts, exec.Prompt)
	r.sessions = append(r.sessions, exec.NodeRun.SessionKey)
	outcome := WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "ok"}}
	if i < len(r.outcomes) {
		outcome = r.outcomes[i]
	}
	r.mu.Unlock()
	return outcome, nil
}

func (r *answerRunner) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.prompts)
}

func (r *answerRunner) promptAt(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i < 0 || i >= len(r.prompts) {
		return ""
	}
	return r.prompts[i]
}

func (r *answerRunner) sessionAt(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i < 0 || i >= len(r.sessions) {
		return ""
	}
	return r.sessions[i]
}

func answerHarness(t *testing.T, runID string) (*Service, *answerRunner, *TaskStore, Task, *WorkflowRun) {
	t.Helper()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), runID)
	runner := &answerRunner{outcomes: []WorkflowNodeResult{
		{Outcome: WorkflowNodeBlocked, Reason: "需要用户在 A/B 之间选择", Output: map[string]any{"question": "选 A 还是 B？"}},
		{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "按 A 完成"}},
	}}
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.WakeWorkflowRun(context.Background(), root.ID, task.ID, "test"); err != nil {
		t.Fatalf("WakeWorkflowRun: %v", err)
	}
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	return svc, runner, store, task, run
}

// 用户答复必须真的进入下一次节点回合：新尝试复用原会话、带着答复重跑、
// 原行证据不被改写。
func TestAnswerWaitingNodeRetriesWithAnswer(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, run := answerHarness(t, "run-answer-retry")
	orig, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("original node run: %v", err)
	}
	if orig.Status != NodeRunWaitingUser {
		t.Fatalf("original status = %q, want waiting_user", orig.Status)
	}

	answered, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, orig.ID, "我希望是A", "act-answer")
	if err != nil {
		t.Fatalf("AnswerWaitingWorkflowNode: %v", err)
	}
	if !created {
		t.Fatal("a fresh answer reported created=false")
	}
	if answered.ID != orig.ID || answered.ExecutionGen != orig.ExecutionGen+1 || answered.NodeID != "build" {
		t.Fatalf("answered row = %+v, want attempt 2 linked to %s", answered, orig.ID)
	}
	if answered.Input["user_answer"] != "我希望是A" || answered.Input["user_answer_activity_id"] != "act-answer" {
		t.Fatalf("answered input = %#v, want the user answer carried on the row", answered.Input)
	}
	if answered.SessionKey != orig.SessionKey || answered.SessionKey == "" {
		t.Fatalf("answered session = %q, want the original session %q", answered.SessionKey, orig.SessionKey)
	}

	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if runner.calls() != 2 {
		t.Fatalf("runner calls = %d, want 2 (blocked + answer)", runner.calls())
	}
	prompt := runner.promptAt(1)
	for _, want := range []string{"我希望是A", "选 A 还是 B？", "用户答复"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("second prompt missing %q:\n%s", want, prompt)
		}
	}
	if got := runner.sessionAt(1); got != orig.SessionKey {
		t.Fatalf("second turn session = %q, want %q (continue the same conversation)", got, orig.SessionKey)
	}

	reloaded, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("reload answer attempt: %v", err)
	}
	if reloaded.Status != NodeRunSuccess {
		t.Fatalf("answer attempt status = %q, want success", reloaded.Status)
	}
	assertPriorNodeOutput(t, store, orig, NodeRunWaitingUser, "reason", "需要用户在 A/B 之间选择")
	events, err := store.ListWorkflowRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowRunEvents: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Type != WorkflowEventNodeRetried || event.NodeRunID != answered.ID {
			continue
		}
		found = true
		if event.Payload["execution_gen"] != float64(1) || event.Payload["answer_activity_id"] != "act-answer" {
			t.Fatalf("retry payload = %#v, want the answer linkage", event.Payload)
		}
	}
	if !found {
		t.Fatal("no node_retried ledger event for the answered attempt")
	}
}

// answerTwiceHarness 让节点连续 blocked 两次，用来复现「第二个答复被当成重放」
// （#152：两个新答复都被静默吞掉，节点只停在等待上）。
func answerTwiceHarness(t *testing.T, runID string) (*Service, *answerRunner, *TaskStore, Task, *WorkflowRun) {
	t.Helper()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("build"), runID)
	runner := &answerRunner{outcomes: []WorkflowNodeResult{
		{Outcome: WorkflowNodeBlocked, Reason: "先选 A 还是 B", Output: map[string]any{"question": "选 A 还是 B？"}},
		{Outcome: WorkflowNodeBlocked, Reason: "再确认范围", Output: map[string]any{"question": "范围多大？"}},
		{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "按 A、全量完成"}},
	}}
	svc.SetWorkflowNodeRunner(runner)
	if err := svc.WakeWorkflowRun(context.Background(), root.ID, task.ID, "test"); err != nil {
		t.Fatalf("WakeWorkflowRun: %v", err)
	}
	waitRuntimeIdle(t, svc, root.ID, task.ID)
	return svc, runner, store, task, run
}

// 节点再次 blocked 后，用户的**新**答复必须建下一次尝试。Router 工具可能
// 仍然给出上一次的 NodeRunID（#152 的两次决策都指向 :execute::0:1），幂等
// 不能凭「已有后继」把新答复当成旧答复的重放吞掉。
func TestAnswerWaitingNodeSameTargetResumesNextQuestion(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, run := answerTwiceHarness(t, "run-answer-stale")
	staleID := workflowNodeRunID(run.ID, "build", "", 0, 1)

	first, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, staleID, "选 A", "act-a")
	if err != nil {
		t.Fatalf("first answer: %v", err)
	}
	if !created || first.ID != staleID || first.ExecutionGen != 1 {
		t.Fatalf("first answer = %+v created=%v, want generation 1", first, created)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)

	// attempt 2 也 blocked；用户的新答复仍然带着陈旧 ID 进来。
	second, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, staleID, "全量", "act-b")
	if err != nil {
		t.Fatalf("second answer: %v", err)
	}
	if !created || second.Attempt != 1 || second.ExecutionGen != 2 {
		t.Fatalf("second answer = %+v created=%v, want generation 2", second, created)
	}
	if second.ID != first.ID {
		t.Fatal("second answer changed node")
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if runner.calls() != 3 {
		t.Fatalf("runner calls = %d, want 3 (blocked + two answers)", runner.calls())
	}
	if got := runner.promptAt(2); !strings.Contains(got, "全量") || !strings.Contains(got, "范围多大") {
		t.Fatalf("third prompt missing the second answer:\n%s", got)
	}
	if got, want := runner.sessionAt(2), runner.sessionAt(0); got != want || got == "" {
		t.Fatalf("third turn session = %q, want the same conversation %q", got, want)
	}
	assertPriorNodeOutput(t, store, first, NodeRunWaitingUser, "question", "范围多大？")
}

// 同一节点留下多行 waiting_user 历史时，不给 ID 也只算一个候选（最新尝试）：
// 不能把同一节点的历史行当成多个节点、要求用户挑一个。
func TestAnswerWaitingNodeRepeatedWaitingRowsCollapseToOneTarget(t *testing.T) {
	ctx := context.Background()
	svc, _, _, task, run := answerTwiceHarness(t, "run-answer-rows")
	if _, _, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, workflowNodeRunID(run.ID, "build", "", 0, 1), "选 A", "act-a"); err != nil {
		t.Fatalf("first answer: %v", err)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)

	second, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, "", "全量", "act-b")
	if err != nil {
		t.Fatalf("second answer without node id: %v", err)
	}
	if !created || second.Attempt != 1 || second.ExecutionGen != 2 {
		t.Fatalf("second answer = %+v created=%v, want generation 2", second, created)
	}
}

// 幂等：apply 重放（或用户重复提交）不能把同一段答复变成第二次重跑。
func TestAnswerWaitingNodeIsIdempotent(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, run := answerHarness(t, "run-answer-idem")
	orig, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("original node run: %v", err)
	}
	first, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, orig.ID, "我希望是A", "act-answer")
	if err != nil {
		t.Fatalf("first answer: %v", err)
	}
	if !created {
		t.Fatal("first answer did not create an attempt")
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	second, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, orig.ID, "我希望是A", "act-answer")
	if err != nil {
		t.Fatalf("replayed answer: %v", err)
	}
	if created {
		t.Fatal("a replayed answer created another attempt")
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if second.ID != first.ID {
		t.Fatalf("replay created %s, want the existing attempt %s", second.ID, first.ID)
	}
	if runner.calls() != 2 {
		t.Fatalf("runner calls = %d, want 2 (a replay must not start another turn)", runner.calls())
	}
}

// 目标不合法时必须明确失败，绝不静默挑一个节点重跑。
func TestAnswerWaitingNodeRejectsBadTargets(t *testing.T) {
	ctx := context.Background()

	t.Run("not_waiting_user", func(t *testing.T) {
		svc, _, store, task, run := answerHarness(t, "run-answer-done")
		if _, _, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, "", "答复", "act-1"); err != nil {
			// The harness leaves exactly one waiting_user node, so answering it once is
			// legal; the second call has no waiting target left.
			t.Fatalf("first answer: %v", err)
		}
		waitRuntimeIdle(t, svc, task.RootID, task.ID)
		if _, _, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, "", "再来一次", "act-2"); err == nil {
			t.Fatal("answering a task with no waiting node succeeded")
		}
		orig, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 1)
		if err != nil || orig.Status != NodeRunSuccess || orig.ExecutionGen != 1 {
			t.Fatalf("completed row changed: %#v err=%v", orig, err)
		}
	})

	t.Run("human_gate_is_not_an_answer_target", func(t *testing.T) {
		store, svc, run, root := newWorkflowCommentFixture(t, "task-answer-gate", "run-answer-gate", humanGateGraph())
		if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
			t.Fatalf("AdvanceWorkflowRun: %v", err)
		}
		gate, err := store.WorkflowNodeRunByKey(ctx, run.ID, "gate", "", 0, 1)
		if err != nil || gate.Status != NodeRunWaitingUser {
			t.Fatalf("gate row = %#v err=%v", gate, err)
		}
		if _, _, err := svc.AnswerWaitingWorkflowNode(ctx, root.ID, run.TaskID, gate.ID, "批准", "act-1"); err == nil {
			t.Fatal("a normal answer replaced the HumanGate decision (D4)")
		}
	})

	t.Run("empty_answer_is_rejected", func(t *testing.T) {
		svc, _, store, task, run := answerHarness(t, "run-answer-empty")
		orig, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 1)
		if err != nil {
			t.Fatalf("original node run: %v", err)
		}
		if _, _, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, orig.ID, "   ", "act-1"); err == nil {
			t.Fatal("an empty answer was accepted")
		}
		if _, _, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, "run-missing:build::0:1", "答复", "act-1"); err == nil {
			t.Fatal("an unknown node run id was accepted")
		}
	})
}

// 没有答复的普通节点回合不能被这段注入污染：只出现在带着答复的重跑上。
func TestAnswerPromptBlockOnlyAppearsForAnsweredAttempts(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, run := answerHarness(t, "run-answer-plain")
	orig, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("original node run: %v", err)
	}
	if strings.Contains(runner.promptAt(0), "用户答复") {
		t.Fatalf("first prompt already contains the answer block:\n%s", runner.promptAt(0))
	}
	if _, _, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, orig.ID, "我希望是A", "act-1"); err != nil {
		t.Fatalf("answer the waiting node: %v", err)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if !strings.Contains(runner.promptAt(1), "用户答复") {
		t.Fatalf("answered attempt prompt lacks the answer block:\n%s", runner.promptAt(1))
	}
}

func assertPriorNodeOutput(t *testing.T, store *TaskStore, old NodeRun, status, key string, want any) {
	t.Helper()
	events, err := store.ListWorkflowRunEvents(context.Background(), old.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Type != WorkflowEventNodeQueued || ev.NodeRunID != old.ID || ev.Payload["execution_gen"] != float64(old.ExecutionGen+1) {
			continue
		}
		out, _ := ev.Payload["previous_output"].(map[string]any)
		if ev.Payload["previous_status"] == status && out[key] == want {
			return
		}
		t.Fatalf("previous %s: %v", key, out[key])
	}
	t.Fatal("missing previous output")
}
