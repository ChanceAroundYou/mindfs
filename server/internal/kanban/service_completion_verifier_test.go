package kanban

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// verifierAgent 是只读复核回合的假 agent：记录调用与请求形状，按脚本回一段
// 文本。block 非 nil 时先等它关闭，用来观察「apply 已返回、复核还没回来」。
type verifierAgent struct {
	mu         sync.Mutex
	calls      int
	requests   []RouterAgentRequest
	deadlines  []time.Time
	closeCalls int
	closedKeys []string
	block      chan struct{}
	reply      string
	err        error
}

func (a *verifierAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	a.calls++
	a.requests = append(a.requests, req)
	if deadline, ok := ctx.Deadline(); ok {
		a.deadlines = append(a.deadlines, deadline)
	}
	block, reply, err := a.block, a.reply, a.err
	a.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return RouterAgentResult{}, ctx.Err()
		}
	}
	if err != nil {
		return RouterAgentResult{}, err
	}
	return RouterAgentResult{SessionKey: req.SessionKey, FinalText: reply}, nil
}

func (a *verifierAgent) CloseRouterSession(ctx context.Context, rootID, sessionKey string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closeCalls++
	a.closedKeys = append(a.closedKeys, sessionKey)
	return nil
}

func (a *verifierAgent) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func (a *verifierAgent) requestAt(i int) RouterAgentRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.requests[i]
}

func insertVerifierDecision(t *testing.T, f *completionFixture, id, summary string) RouterDecision {
	t.Helper()
	decision := RouterDecision{
		ID:          id,
		TaskID:      f.task.ID,
		RootID:      f.root.ID,
		TurnID:      "turn-" + id,
		TriggerKind: RouterTriggerUserMessage,
		Status:      RouterDecisionApplied,
		Actions:     []RouterAction{completionAction(summary)},
	}
	must(t, NewRouterStore(f.store.db).InsertDecision(context.Background(), &decision), "InsertDecision")
	return decision
}

func completionRecord(t *testing.T, f *completionFixture) TaskCompletion {
	t.Helper()
	completion, found, err := f.store.GetTaskCompletion(context.Background(), f.task.ID)
	must(t, err, "GetTaskCompletion")
	if !found {
		t.Fatal("task_completion row missing")
	}
	return completion
}

func waitCompletionStatus(t *testing.T, f *completionFixture, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if completionRecord(t, f).Status == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("completion status = %q, want %q within %s", completionRecord(t, f).Status, want, timeout)
}

// TestVerifierPassCommits：复核判定 pass 就直接收尾，任务落到 success。
func TestVerifierPassCommits(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	agent := &verifierAgent{reply: `{"verdict":"pass","findings":["工作区里能看到 README.md 已更新"]}`}
	f.svc.SetRouterAgent(agent)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeCoordinate, Agent: "claude", Model: "sonnet"})
	insertVerifierDecision(t, f, "dec-verify-pass", "文档改完了")

	report := f.evaluate(t)
	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, "dec-verify-pass"); err != nil {
		t.Fatalf("verifyCompletion: %v", err)
	}

	if got := agent.callCount(); got != 1 {
		t.Fatalf("verifier calls = %d, want 1", got)
	}
	req := agent.requestAt(0)
	if !req.ReadOnly {
		t.Fatal("verifier turn must be read-only")
	}
	if !strings.HasPrefix(req.SessionKey, "verify-") || !strings.Contains(req.SessionKey, f.run.ID) {
		t.Fatalf("verifier session key = %q, want verify-…-<run>-…", req.SessionKey)
	}
	if strings.TrimSpace(req.Cwd) == "" {
		t.Fatal("verifier turn needs the task workspace as cwd")
	}
	if !strings.Contains(req.Prompt, "所有节点都已结束") && !strings.Contains(req.Prompt, "没有执行记录") {
		t.Fatalf("verifier prompt must carry the gaps: %s", req.Prompt)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %q, want success", task.Status)
	}
	completion := completionRecord(t, f)
	if completion.Status != CompletionStatusCompleted || completion.VerifierVerdict != CompletionVerdictPass {
		t.Fatalf("completion = %+v, want completed/pass", completion)
	}
	if len(report.Items) == 0 {
		t.Fatal("fixture report should carry the uncovered items")
	}
}

// TestVerifierFailBlocks：复核判定 fail 就按未完成处理并落事件。
func TestVerifierFailBlocks(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	agent := &verifierAgent{reply: `{"verdict":"fail","findings":["工作区没有任何改动"],"missing":["build 日志"]}`}
	f.svc.SetRouterAgent(agent)
	insertVerifierDecision(t, f, "dec-verify-fail", "都做完了")

	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, "dec-verify-fail"); err != nil {
		t.Fatalf("verifyCompletion: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want waiting_user", task.Status)
	}
	completion := completionRecord(t, f)
	if completion.Status != CompletionStatusBlocked || completion.VerifierVerdict != CompletionVerdictFail {
		t.Fatalf("completion = %+v, want blocked/fail", completion)
	}
	if events := completionBlockedEvents(t, f); len(events) != 1 {
		t.Fatalf("completion_blocked events = %d, want 1", len(events))
	}
	notices := completionNoticeEvents(t, f, "completion-verifier:dec-verify-fail")
	if len(notices) != 1 || !strings.Contains(completionNoticeBody(t, notices[0]), "工作区没有任何改动") {
		t.Fatalf("verifier finding notice = %+v, want it to quote the finding", notices)
	}
}

// TestVerifierGarbageIsUncertain：读不懂的输出不能当通过。
func TestVerifierGarbageIsUncertain(t *testing.T) {
	verdict, findings, err := parseVerifierVerdict("好的，我看了一下，应该没问题。")
	if verdict != CompletionVerdictUncertain || err == nil {
		t.Fatalf("garbage verdict = %q err=%v, want uncertain with an error", verdict, err)
	}
	if len(findings) != 0 {
		t.Fatalf("garbage findings = %v, want none", findings)
	}

	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	f.svc.SetRouterAgent(&verifierAgent{reply: "我觉得可以收尾了"})
	insertVerifierDecision(t, f, "dec-verify-garbage", "好了")

	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, "dec-verify-garbage"); err != nil {
		t.Fatalf("verifyCompletion: %v", err)
	}
	if completion := completionRecord(t, f); completion.Status != CompletionStatusBlocked || completion.VerifierVerdict != CompletionVerdictUncertain {
		t.Fatalf("completion = %+v, want blocked/uncertain", completion)
	}
}

// TestVerifierUnavailableFailsClosed：没有 Claude 复核能力时按未完成处理，
// 并且明写「复核不可用」。
func TestVerifierUnavailableFailsClosed(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	insertVerifierDecision(t, f, "dec-verify-missing", "好了")

	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, "dec-verify-missing"); err != nil {
		t.Fatalf("verifyCompletion: %v", err)
	}

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want waiting_user", task.Status)
	}
	if completion := completionRecord(t, f); completion.Status != CompletionStatusBlocked {
		t.Fatalf("completion = %+v, want blocked", completion)
	}
	notices := completionNoticeEvents(t, f, "completion-verifier-unavailable:dec-verify-missing")
	if len(notices) != 1 || !strings.Contains(completionNoticeBody(t, notices[0]), "复核不可用") {
		t.Fatalf("unavailable notice = %+v, want it to say the verifier is unavailable", notices)
	}
}

// TestVerifierReusesVerdictByReportHash：同一 (run, 缺口) 只复核一次，重复
// 的完成声明直接复用已存结论。
func TestVerifierReusesVerdictByReportHash(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	agent := &verifierAgent{reply: `{"verdict":"fail","findings":["还差东西"]}`}
	f.svc.SetRouterAgent(agent)
	decision := insertVerifierDecision(t, f, "dec-reuse-1", "好了")

	report := f.evaluate(t)
	if err := f.svc.beginCompletionVerification(ctx, f.store, f.task, f.run, report, decision, "好了"); err != nil {
		t.Fatalf("beginCompletionVerification: %v", err)
	}
	// begin 之后复核在后台跑，等它把结论写回来。
	waitCompletionStatus(t, f, CompletionStatusBlocked, 10*time.Second)
	if got := agent.callCount(); got != 1 {
		t.Fatalf("verifier calls = %d, want 1", got)
	}

	// 同一缺口再宣告一次完成：不再调模型，直接按已存结论驳回。
	again := insertVerifierDecision(t, f, "dec-reuse-2", "真的好了")
	if err := f.svc.beginCompletionVerification(ctx, f.store, f.task, f.run, report, again, "真的好了"); err != nil {
		t.Fatalf("second beginCompletionVerification: %v", err)
	}
	if got := agent.callCount(); got != 1 {
		t.Fatalf("verifier calls after reuse = %d, want 1", got)
	}
	if completion := completionRecord(t, f); completion.Status != CompletionStatusBlocked || completion.VerifierVerdict != CompletionVerdictFail {
		t.Fatalf("completion = %+v, want the stored fail verdict applied", completion)
	}
}

// TestVerifierApplyReturnsBeforeVerdict：apply 只落 verifying 就返回，复核在
// 后台跑完再改结论 —— 复核回合不能占住 Router 回合。
func TestVerifierApplyReturnsBeforeVerdict(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	agent := &verifierAgent{reply: `{"verdict":"pass"}`, block: make(chan struct{})}
	f.svc.SetRouterAgent(agent)
	decision := insertVerifierDecision(t, f, "dec-async", "好了")

	report := f.evaluate(t)
	if err := f.svc.beginCompletionVerification(ctx, f.store, f.task, f.run, report, decision, "好了"); err != nil {
		t.Fatalf("beginCompletionVerification: %v", err)
	}
	if completion := completionRecord(t, f); completion.Status != CompletionStatusVerifying {
		t.Fatalf("completion status = %q, want verifying before the verdict arrives", completion.Status)
	}
	if notices := completionNoticeEvents(t, f, "completion-verifying:dec-async"); len(notices) != 1 {
		t.Fatalf("verifying notices = %d, want 1 visible note", len(notices))
	}

	close(agent.block)
	waitCompletionStatus(t, f, CompletionStatusCompleted, 10*time.Second)
}

// slowVerifierAgent 模拟「持续产出但耗时较长」的复核回合。
type slowVerifierAgent struct {
	verifierAgent
	delay time.Duration
}

func (a *slowVerifierAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	select {
	case <-time.After(a.delay):
	case <-ctx.Done():
		return RouterAgentResult{}, ctx.Err()
	}
	return a.verifierAgent.RunRouterTurn(ctx, req)
}

// cancelingVerifierAgent 模拟 2026-11-25 的现场：回合自己把 ctx 弄成已过期，
// 然后返回超时错误。旧实现拿这个死 ctx 去写「复核不可用」系统行、park 任务，
// 三步全部静默失败，界面永远停在「正在独立复核」。
type cancelingVerifierAgent struct {
	verifierAgent
	cancel context.CancelFunc
}

func (a *cancelingVerifierAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	a.calls++
	a.requests = append(a.requests, req)
	a.mu.Unlock()
	a.cancel()
	return RouterAgentResult{}, context.DeadlineExceeded
}

func (a *verifierAgent) deadlineAt(i int) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if i >= len(a.deadlines) {
		return time.Time{}, false
	}
	return a.deadlines[i], true
}

// TestVerifierSlowTurnStillAppliesVerdict：复核耗时超过旧的 120 秒硬上限、
// 但一直有事件时，必须拿到结论而不是被拦腰砍断。
//
// 现场：复核读了 73 次工作区、跑了 5 分 43 秒并算出 pass，120 秒硬切把结论
// 丢掉，界面只剩「正在独立复核」。因此这里同时钉住两件事：
//  1. RouterAgentRequest.Timeout 是空闲预算（90s），不是总时长；
//  2. 外层 ctx 的总预算足够长（10 分钟量级），不是 90s+30s。
func TestVerifierSlowTurnStillAppliesVerdict(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	agent := &slowVerifierAgent{
		verifierAgent: verifierAgent{reply: `{"verdict":"pass","findings":["工作区产物齐全"]}`},
		delay:         150 * time.Millisecond,
	}
	f.svc.SetRouterAgent(agent)
	decision := insertVerifierDecision(t, f, "dec-slow-verifier", "都做完了")

	report := f.evaluate(t)
	if err := f.svc.beginCompletionVerification(ctx, f.store, f.task, f.run, report, decision, "都做完了"); err != nil {
		t.Fatalf("beginCompletionVerification: %v", err)
	}
	waitCompletionStatus(t, f, CompletionStatusCompleted, 10*time.Second)

	if notices := completionNoticeEvents(t, f, "completion-verifier-unavailable:"); len(notices) != 0 {
		t.Fatalf("慢但持续的复核被当成不可用：%+v", notices)
	}
	req := agent.requestAt(0)
	if req.Timeout != completionVerifierIdleTimeout {
		t.Fatalf("RouterAgentRequest.Timeout = %v, want 空闲判据 %v", req.Timeout, completionVerifierIdleTimeout)
	}
	deadline, ok := agent.deadlineAt(0)
	if !ok {
		t.Fatal("复核回合没有总预算 deadline")
	}
	if remaining := time.Until(deadline); remaining < 5*time.Minute {
		t.Fatalf("复核回合总预算只剩 %v：仍可能在持续产出时被硬切", remaining)
	}
}

// TestVerifierFailureAfterDeadlineStillWritesState：回合 ctx 已经过期时，
// 收尾的写库与关会话仍必须成功（脱离取消的 ctx）。
func TestVerifierFailureAfterDeadlineStillWritesState(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newCompletionFixture(t, nil)
	agent := &cancelingVerifierAgent{cancel: cancel}
	f.svc.SetRouterAgent(agent)
	decision := insertVerifierDecision(t, f, "dec-dead-ctx", "都做完了")
	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID:     f.task.ID,
		RunID:      f.run.ID,
		Status:     CompletionStatusVerifying,
		DecisionID: decision.ID,
		UpdatedAt:  time.Now().UTC(),
	}), "seed verifying")

	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, decision.ID); err != nil {
		t.Fatalf("verifyCompletion 收尾不应因原 ctx 已取消而失败：%v", err)
	}

	notices := completionNoticeEvents(t, f, "completion-verifier-unavailable:dec-dead-ctx")
	if len(notices) != 1 {
		t.Fatalf("completion-verifier-unavailable 通知 = %d, want 1（dead ctx 把写库吞了）", len(notices))
	}
	if !strings.Contains(completionNoticeBody(t, notices[0]), "独立复核不可用") {
		t.Fatalf("不可用通知正文 = %q", completionNoticeBody(t, notices[0]))
	}
	if got := completionRecord(t, f).Status; got != CompletionStatusBlocked {
		t.Fatalf("completion status = %q, want blocked", got)
	}
	task, err := f.store.GetTask(context.Background(), f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusPending {
		t.Fatalf("task status = %q, want %q", task.Status, StatusPending)
	}
	agent.mu.Lock()
	closeCalls := agent.closeCalls
	agent.mu.Unlock()
	if closeCalls != 1 {
		t.Fatalf("CloseRouterSession calls = %d, want 1（被放弃的运行时必须关掉）", closeCalls)
	}
}

// cancelThenPassVerifierAgent 模拟「回合成功算出结论、但恰好在那一刻 ctx 被取消」：
// 先取消回合 ctx，再返回一段 pass 结论。旧实现用原 ctx 落盘会失败，任务停在 verifying。
type cancelThenPassVerifierAgent struct {
	verifierAgent
	cancel context.CancelFunc
}

func (a *cancelThenPassVerifierAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	a.calls++
	a.requests = append(a.requests, req)
	a.mu.Unlock()
	a.cancel()
	return RouterAgentResult{SessionKey: req.SessionKey, FinalText: `{"verdict":"pass","findings":["工作区里能看到 README.md 已更新"]}`}, nil
}

// TestVerifierSuccessAfterDeadlineStillAppliesVerdict：复核成功返回、但返回那一刻 ctx
// 已被取消时，结论仍必须落盘并收尾 —— 否则 task_completion 会停在 verifying。
func TestVerifierSuccessAfterDeadlineStillAppliesVerdict(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newCompletionFixture(t, nil)
	agent := &cancelThenPassVerifierAgent{cancel: cancel}
	f.svc.SetRouterAgent(agent)
	decision := insertVerifierDecision(t, f, "dec-pass-dead-ctx", "都做完了")

	if err := f.svc.verifyCompletion(ctx, f.task.ID, f.run.ID, decision.ID); err != nil {
		t.Fatalf("verifyCompletion 落盘不应因原 ctx 已取消而失败：%v", err)
	}

	task, err := f.store.GetTask(context.Background(), f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %q, want success（pass 结论没有落盘）", task.Status)
	}
	if c := completionRecord(t, f); c.Status != CompletionStatusCompleted || c.VerifierVerdict != CompletionVerdictPass {
		t.Fatalf("completion = %+v, want completed/pass", c)
	}
}

// 复核正常返回「无法判定」且报告里没有可定位缺口时，不能写出「还有 0 项完成
// 条件不成立」再阻塞（#159 12-05 09:40）。放行收尾，但把 contract_unknown
// 留在系统行里可审计。读不懂的输出（trusted=false）仍按未完成处理。
func TestVerifierWellFormedUncertainWithoutGapsCompletes(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	report := CompletionReport{RunID: f.run.ID}
	decision := RouterDecision{ID: "dec-verify-unknown", TaskID: f.task.ID, TurnID: "turn-verify"}
	must(t, f.svc.applyVerifierVerdict(ctx, f.store, f.task, f.run, report, decision, "好了", CompletionVerdictUncertain, nil, true), "applyVerifierVerdict")

	task, err := f.store.GetTask(ctx, f.task.ID)
	must(t, err, "GetTask")
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %q, want success", task.Status)
	}
	if completion := completionRecord(t, f); completion.Status != CompletionStatusCompleted {
		t.Fatalf("completion = %+v, want completed", completion)
	}
	notices := completionNoticeEvents(t, f, "completion-verifier-unknown:dec-verify-unknown")
	if len(notices) != 1 || !strings.Contains(completionNoticeBody(t, notices[0]), "contract_unknown") {
		t.Fatalf("contract_unknown notice = %+v", notices)
	}
}

// 同样的「无法判定」但如果输出是读不懂的（trusted=false），必须继续阻塞。
func TestVerifierUntrustedUncertainStillBlocks(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	report := CompletionReport{RunID: f.run.ID}
	decision := RouterDecision{ID: "dec-verify-garbage", TaskID: f.task.ID, TurnID: "turn-verify"}
	must(t, f.svc.applyVerifierVerdict(ctx, f.store, f.task, f.run, report, decision, "好了", CompletionVerdictUncertain, nil, false), "applyVerifierVerdict")

	if completion := completionRecord(t, f); completion.Status != CompletionStatusBlocked {
		t.Fatalf("completion = %+v, want blocked", completion)
	}
}

// 旧测试的 fixture 只有一份任务库，生产由启动复核的调用方直接传入绑定的库。
func (s *Service) verifyCompletion(ctx context.Context, taskID, runID, decisionID string) error {
	roots := s.Roots.ListRoots()
	if len(roots) != 1 {
		return ErrRouterReadUnauthorized
	}
	store, err := s.taskStore(roots[0].ID)
	if err != nil {
		return err
	}
	return s.verifyStoredCompletion(ctx, store, taskID, runID, decisionID, s.RouterConfig())
}
