package kanban

import (
	"context"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

type fakeTailReader struct {
	blocks map[string][]RouterTranscriptBlock
}

func (f *fakeTailReader) ReadSessionBlocks(_ context.Context, _, sessionKey string) ([]RouterTranscriptBlock, error) {
	return f.blocks[sessionKey], nil
}

func insertRunflowNode(t *testing.T, s *Service, store *TaskStore, root fs.RootInfo, nr RunflowNode) RunflowNode {
	t.Helper()
	if _, ok, err := store.ClaimRunflowNode(context.Background(), nr); err != nil || !ok {
		t.Fatalf("claim node run %s: ok=%v err=%v", nr.ID, ok, err)
	}
	_ = s
	_ = root
	return nr
}

func TestSupervisionUnknownNodesSeparateFromFailed(t *testing.T) {
	f := newRouterEventFixture(t)
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": "pending"})
	base := time.Now().UTC()
	insertRunflowNode(t, f.svc, f.store, f.root, RunflowNode{
		ID: "nr-unknown", RunID: run.ID, NodeID: "agent-1",
		Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonRecoveryRequired, SessionKey: "sess-unknown",
		StartedAt: base.Add(-time.Minute), FinishedAt: base.Add(-time.Minute),
		Output: map[string]any{"reason": "startup_ambiguous_side_effect"},
	})
	task, err := f.store.GetTask(context.Background(), "task-1")
	must(t, err, "GetTask")
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}})
	obs := f.svc.supervisionObservation(context.Background(), f.store, task, run, base)
	if obs == nil {
		t.Fatal("observation nil")
	}
	if len(obs.UnknownNodes) != 1 || obs.UnknownNodes[0].RunflowNodeID != "nr-unknown" {
		t.Fatalf("unknown_nodes=%+v want the unknown attempt listed separately", obs.UnknownNodes)
	}
	for _, n := range obs.FailedNodes {
		if n.RunflowNodeID == "nr-unknown" {
			t.Fatal("unknown attempt must not be presented as a plain failed node")
		}
	}
}

func TestEvidenceGateRejectsUnreadAssertionAndBareRetry(t *testing.T) {
	brief := &SituationBrief{
		Task:    RouterBriefTask{ID: "task-1", RootID: "root", Status: StatusRunning},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage},
		Supervision: &SupervisionObservation{
			Mode: RouterSupervisionOn, RunID: "run-1", TaskID: "task-1",
			UnknownNodes: []SupervisionNodeState{{NodeID: "agent-1", RunflowNodeID: "nr-unknown", Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonRecoveryRequired, FailureKind: SupervisionFailureUncertain}},
		},
	}
	cfg := RouterConfig{Mode: RouterModeRoute, Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}}.Normalized()
	say := []RouterAction{{Kind: RouterActionSay, Body: "已读 worker 会话确认进度：没有任何工具调用，节点已经停了。"}}
	if err := validateRouterActions(brief, say, cfg); err == nil {
		t.Fatal("say asserting a transcript read without any read evidence must be rejected")
	}
	retry := []RouterAction{{Kind: RouterActionRetryNode, RunflowNodeID: "nr-unknown"}}
	if err := validateRouterActions(brief, retry, cfg); err == nil {
		t.Fatal("retry of an unknown node without transcript evidence must be rejected")
	}
	// startup_reconcile 的禁执行白名单已按 2026-12-17 裁决移除：读过会话后，
	// retry 在该触发下照常放行（证据门保留，白名单不再保留）。
	brief.Trigger.Kind = RouterTriggerStartup
	brief.TranscriptEvidence = true
	if err := validateRouterActions(brief, retry, cfg); err != nil {
		t.Fatalf("startup_reconcile retry with transcript evidence should pass: %v", err)
	}
}

func TestEvidenceGateAllowsRetryAfterRead(t *testing.T) {
	obs := &SupervisionObservation{
		Mode: RouterSupervisionOn, RunID: "run-1", TaskID: "task-1",
		UnknownNodes: []SupervisionNodeState{{NodeID: "agent-1", RunflowNodeID: "nr-unknown", Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonRecoveryRequired,
			FailureKind: SupervisionFailureUncertain,
			Progress:    &NodeProgressView{LatestText: "fit 仍在远端运行", InFlightTool: "Bash 远端 fit"}}},
	}
	brief := &SituationBrief{
		Task:    RouterBriefTask{ID: "task-1", RootID: "root", Status: StatusRunning},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage}, Supervision: obs,
	}
	cfg := RouterConfig{Mode: RouterModeRoute, Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}}.Normalized()
	retry := []RouterAction{{Kind: RouterActionRetryNode, RunflowNodeID: "nr-unknown"}}
	if err := validateRouterActions(brief, retry, cfg); err != nil {
		t.Fatalf("retry with brief transcript progress must pass: %v", err)
	}
}

func TestBriefProgressInjectionAndCap(t *testing.T) {
	f := newRouterEventFixture(t)
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": "pending"})
	base := time.Now().UTC()
	insertRunflowNode(t, f.svc, f.store, f.root, RunflowNode{
		ID: "nr-unknown", RunID: run.ID, NodeID: "agent-1",
		Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonRecoveryRequired, SessionKey: "sess-unknown",
		StartedAt: base.Add(-time.Hour), FinishedAt: base.Add(-45 * time.Minute),
		Output: map[string]any{"reason": "startup_ambiguous_side_effect"},
	})
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}})
	f.svc.SetRouterTranscriptReader(&fakeTailReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-unknown": {{Type: "text", Text: "参数已冻结，单次 fit 在远端 cai 运行约 49 分钟"}},
	}})
	f.svc.SetRouterToolCallReplayReader(&fakeToolCallReader{calls: map[string][]RouterToolCallBlock{
		"sess-unknown": {{CallID: "c1", Title: "Bash ssh cai fit", Status: "running", Paths: []string{"/tmp/work"}}},
	}})
	rs := newRouterService(f.svc, f.root.ID, f.svc.RouterConfig(), f.store)
	brief, err := rs.turnBrief(context.Background(), "task-1",
		RouterTrigger{Kind: RouterTriggerUserMessage, TaskID: "task-1", RootID: f.root.ID, Mode: RouterModeRoute},
		f.svc.RouterConfig())
	if err != nil {
		t.Fatalf("turnBrief: %v", err)
	}
	if brief.Supervision == nil || len(brief.Supervision.UnknownNodes) != 1 {
		t.Fatalf("brief supervision=%+v want one unknown node", brief.Supervision)
	}
	p := brief.Supervision.UnknownNodes[0].Progress
	if p == nil {
		t.Fatal("unknown node carries no progress view in brief")
	}
	if !strings.Contains(p.LatestText, "fit") || p.InFlightTool == "" {
		t.Fatalf("progress incomplete: %+v", p)
	}
	if briefSize(brief) > routerBriefMaxBytes {
		t.Fatalf("brief over cap after injection: %d > %d", briefSize(brief), routerBriefMaxBytes)
	}
}

func TestRetryCarriesPrevAttemptProgress(t *testing.T) {
	f := newRouterEventFixture(t)
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": "pending"})
	insertRunflowNode(t, f.svc, f.store, f.root, RunflowNode{
		ID: "nr-unknown", RunID: run.ID, NodeID: "agent-1",
		Status: RunflowNodePending, PendingReason: RunflowNodePendingReasonRecoveryRequired, SessionKey: "sess-unknown",
		Output: map[string]any{"reason": "startup_ambiguous_side_effect", "summary": "长跑 fit 已启动，产物在远端"},
	})
	f.svc.SetRouterTranscriptReader(&fakeTailReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-unknown": {{Type: "text", Text: "已经启动远端 fit，PID 4168471，不要重复启动"}},
	}})
	ctx := context.Background()
	retried, err := f.svc.RetryFailedWorkflowNode(ctx, f.root.ID, "task-1", "nr-unknown", "resume")
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	progress, _ := retried.Input["prev_attempt_progress"].(string)
	if !strings.Contains(progress, "远端 fit") && !strings.Contains(progress, "PID 4168471") {
		t.Fatalf("prev_attempt_progress = %q, want previous session progress", progress)
	}
	prompt := withPrevAttemptPrompt(ctx, f.store, retried, "请完成校准节点。")
	if !strings.Contains(prompt, "上一次尝试") || !strings.Contains(prompt, "远端 fit") {
		t.Fatalf("prompt missing prev-attempt section:\n%s", prompt)
	}
	prompt2 := withPrevAttemptPrompt(ctx, f.store, retried, prompt)
	if strings.Count(prompt2, "上一次尝试的进度") != 1 {
		t.Fatalf("prev-attempt section duplicated on replay:\n%s", prompt2)
	}
}
