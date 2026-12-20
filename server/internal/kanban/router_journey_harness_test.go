package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type journeyRouterCall struct {
	Tool string
	Args map[string]any
}

type journeyToolResult struct {
	Turn   int
	Tool   string
	Args   map[string]any
	Output string
	Err    string
}

// journeyRouterAgent 是脚本化 Router 模型：只产出工具调用，所有工具 handler
// 都由真实 Router 注入并执行，不直接改库或伪造决策。
type journeyRouterAgent struct {
	mu          sync.Mutex
	steps       [][]journeyRouterCall
	turns       int
	prompts     []string
	toolResults []journeyToolResult
}

func (a *journeyRouterAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	turn := a.turns
	a.turns++
	a.prompts = append(a.prompts, req.Prompt)
	var calls []journeyRouterCall
	if turn < len(a.steps) {
		calls = append(calls, a.steps[turn]...)
	}
	a.mu.Unlock()

	tools := make(map[string]RouterToolSpec, len(req.Tools))
	for _, spec := range req.Tools {
		tools[spec.Name] = spec
	}
	for _, call := range calls {
		spec, ok := tools[call.Tool]
		if !ok {
			return RouterAgentResult{}, fmt.Errorf("journey turn %d: tool not exposed: %s", turn, call.Tool)
		}
		args := call.Args
		if args == nil {
			args = map[string]any{}
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return RouterAgentResult{}, fmt.Errorf("journey turn %d marshal %s: %w", turn, call.Tool, err)
		}
		output, callErr := spec.Handler(ctx, raw)
		a.mu.Lock()
		a.toolResults = append(a.toolResults, journeyToolResult{Turn: turn, Tool: call.Tool, Args: args, Output: output})
		if callErr != nil {
			a.toolResults[len(a.toolResults)-1].Err = callErr.Error()
		}
		a.mu.Unlock()
		if callErr != nil {
			return RouterAgentResult{}, fmt.Errorf("journey turn %d tool %s: %w", turn, call.Tool, callErr)
		}
	}
	sessionKey := strings.TrimSpace(req.SessionKey)
	if sessionKey == "" {
		sessionKey = "journey-router-session"
	}
	return RouterAgentResult{
		SessionKey: sessionKey,
		Meta: RouterTurnMeta{
			FinalText:        fmt.Sprintf("journey turn %d done", turn),
			PromptTokens:     17,
			CompletionTokens: 9,
		},
	}, nil
}

func (a *journeyRouterAgent) CloseRouterSession(context.Context, string, string) error { return nil }

func (a *journeyRouterAgent) snap() (int, []journeyToolResult, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.turns, append([]journeyToolResult(nil), a.toolResults...), append([]string(nil), a.prompts...)
}

func (a *journeyRouterAgent) resultsFor(turn int, tool string) []journeyToolResult {
	_, results, _ := a.snap()
	out := []journeyToolResult{}
	for _, r := range results {
		if r.Turn == turn && r.Tool == tool {
			out = append(out, r)
		}
	}
	return out
}

type journeyNodeExecution struct {
	RunID         string
	NodeID        string
	RunflowNodeID string
	Attempt       int
	SessionKey    string
	PrefilledKey  string
	Prompt        string
	OutputSummary string
	Defective     bool
}

// journeyNodeRunner 代替节点会话适配器：真实 workflow 服务决定何时跑、跑哪个节点、
// 绑定哪条会话；这里只记录执行并返回节点结果，不直接写 workflow 表。
type journeyNodeRunner struct {
	mu    sync.Mutex
	execs []journeyNodeExecution
	// sessionKeys 把节点 ID 映射到首次生成的会话；后续 attempt 若预先带了
	// RunflowNode.SessionKey 则沿用预填值，用来验证 reopen 后真正复用原会话。
	sessionKeys map[string]string
	// defectFirstFix 让场景 4 的首版修复带缺陷，供用户后续指出并要求重开。
	defectFirstFix bool
}

func newJourneyNodeRunner() *journeyNodeRunner {
	return &journeyNodeRunner{sessionKeys: map[string]string{}}
}

func (r *journeyNodeRunner) sessionKeyFor(exec WorkflowNodeExecution) string {
	if key := strings.TrimSpace(exec.RunflowNode.SessionKey); key != "" {
		return key
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if key := r.sessionKeys[exec.Node.ID]; key != "" {
		return key
	}
	key := fmt.Sprintf("journey-session-%s-%s-a%d", exec.Run.ID, exec.Node.ID, exec.RunflowNode.Attempt)
	r.sessionKeys[exec.Node.ID] = key
	return key
}

func (r *journeyNodeRunner) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	return r.sessionKeyFor(exec), nil
}

func (r *journeyNodeRunner) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	prefilled := strings.TrimSpace(exec.RunflowNode.SessionKey)
	key := r.sessionKeyFor(exec)
	summary := fmt.Sprintf("%s 完成（attempt=%d）", exec.Node.ID, exec.RunflowNode.Attempt)
	first := len(r.execsFor(exec.Node.ID)) == 0
	defective := false
	if exec.Node.ID == "fix" && first && r.defectFirstFix {
		summary = "初版修复：主流程通过，但边界分支仍有缺陷"
		defective = true
	}
	if exec.Node.ID == "fix" && first && !defective {
		summary = fmt.Sprintf("fix 完成（attempt=%d）：修复并验证通过", exec.RunflowNode.Attempt)
	}
	if exec.Node.ID == "fix" && !first {
		summary = "修复完成：边界分支已修正并验证通过"
	}
	prompt := ""
	if exec.Node.Params != nil {
		prompt, _ = exec.Node.Params["prompt"].(string)
	}
	r.mu.Lock()
	r.execs = append(r.execs, journeyNodeExecution{
		RunID: exec.Run.ID, NodeID: exec.Node.ID, RunflowNodeID: exec.RunflowNode.ID,
		Attempt: exec.RunflowNode.Attempt, SessionKey: key, PrefilledKey: prefilled,
		Prompt: prompt, OutputSummary: summary, Defective: defective,
	})
	r.mu.Unlock()
	return WorkflowNodeResult{
		Outcome:    WorkflowNodeDone,
		SessionKey: key,
		Output: map[string]any{
			"summary":  summary,
			"verified": !defective,
		},
	}, nil
}

func (r *journeyNodeRunner) snapshot() []journeyNodeExecution {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]journeyNodeExecution(nil), r.execs...)
}

func (r *journeyNodeRunner) execsFor(nodeID string) []journeyNodeExecution {
	all := r.snapshot()
	out := []journeyNodeExecution{}
	for _, exec := range all {
		if exec.NodeID == nodeID {
			out = append(out, exec)
		}
	}
	return out
}

func journeyPlanArgs() map[string]any {
	return map[string]any{
		"reason": "先把模糊症状拆成相互依赖的调查与修复节点",
		"graph": map[string]any{
			"nodes": []any{
				map[string]any{
					"id": "investigate", "name": "调查根因", "kind": NodeKindAgent,
					"params": map[string]any{
						"prompt":           "调查登录偶发失败的范围与根因，给出可验证的修复目标",
						"writes_workspace": false,
					},
				},
				map[string]any{
					"id": "fix", "name": "修复并验证", "kind": NodeKindAgent,
					"params": map[string]any{
						"prompt":           "依据调查结果修复问题并验证边界分支",
						"writes_workspace": false,
					},
				},
			},
			"edges": []any{map[string]any{"from": "investigate", "to": "fix"}},
		},
	}
}

func journeyWait(t *testing.T, timeout time.Duration, cond func() bool, label string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("journey wait timeout: %s", label)
}

func journeyDecisions(t *testing.T, f *routeFixture) []*RouterDecision {
	t.Helper()
	rows, err := NewRouterStore(f.store.db).ListDecisions(context.Background(), "task-1", 100, time.Time{})
	if err != nil {
		t.Fatalf("ListDecisions: %v", err)
	}
	// ListDecisions 是倒序；翻成时间顺序，索引对应第 N 个 Router 回合。
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

func journeyWaitDecision(t *testing.T, f *routeFixture, want int) *RouterDecision {
	t.Helper()
	var got *RouterDecision
	journeyWait(t, 5*time.Second, func() bool {
		rows := journeyDecisions(t, f)
		if len(rows) < want {
			return false
		}
		got = rows[want-1]
		return got.Status != RouterDecisionApplying
	}, fmt.Sprintf("decision #%d terminal", want))
	if got.Status != RouterDecisionApplied {
		t.Fatalf("decision #%d status=%s err=%q actions=%+v", want, got.Status, got.Error, got.Actions)
	}
	waitRouterLaneIdle(t, f.router, "task-1", true)
	return got
}

func journeyEvents(t *testing.T, f *routeFixture) []RouterEvent {
	t.Helper()
	events, err := f.svc.ListRouterEventsForTask(context.Background(), f.rootID, "task-1")
	if err != nil {
		t.Fatalf("ListRouterEventsForTask: %v", err)
	}
	return events
}

func journeyEventCount(events []RouterEvent, kind RouterEventKind, status string) int {
	n := 0
	for _, ev := range events {
		if ev.Kind == kind && (status == "" || ev.Status == status) {
			n++
		}
	}
	return n
}

func journeyRunflowNodesByNode(t *testing.T, f *routeFixture, runID, nodeID string) []RunflowNode {
	t.Helper()
	rows, err := f.store.ListRunflowNodes(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	out := []RunflowNode{}
	for _, row := range rows {
		if row.NodeID == nodeID {
			out = append(out, row)
		}
	}
	return out
}

func journeyTask(t *testing.T, f *routeFixture) Task {
	t.Helper()
	task, err := f.store.GetTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return task
}

func journeyCompletionReport(t *testing.T, f *routeFixture) (TaskCompletion, CompletionReport) {
	t.Helper()
	completion, found, err := f.store.GetTaskCompletion(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTaskCompletion: %v", err)
	}
	if !found {
		t.Fatal("task_completion row missing")
	}
	var report CompletionReport
	if err := json.Unmarshal([]byte(completion.ReportJSON), &report); err != nil {
		t.Fatalf("unmarshal completion report: %v", err)
	}
	return completion, report
}

// journeyWaitInitialRun 等首轮 run 跑到两节点成功，并等真实结算写出 run_settled。
func journeyWaitInitialRun(t *testing.T, f *routeFixture, wantNodes int) (*Runflow, []RunflowNode) {
	t.Helper()
	var runID string
	journeyWait(t, 8*time.Second, func() bool {
		runs, err := f.store.ListRunflowsForTask(context.Background(), "task-1")
		if err != nil || len(runs) == 0 {
			return false
		}
		runID = runs[0].ID
		rows, err := f.store.ListRunflowNodes(context.Background(), runID)
		if err != nil || len(rows) < wantNodes {
			return false
		}
		for _, row := range rows {
			if row.Status != RunflowNodeSuccess {
				return false
			}
		}
		events := journeyEvents(t, f)
		return journeyEventCount(events, RouterEventRunSettled, RouterEventPending) >= 1
	}, "initial run nodes success and run_settled pending")
	run, err := f.store.RunflowByID(context.Background(), runID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	rows, err := f.store.ListRunflowNodes(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	return run, rows
}

func journeyWaitRunIdle(t *testing.T, f *routeFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
	}
}

func journeyAssertNoToolErrors(t *testing.T, agent *journeyRouterAgent) {
	t.Helper()
	_, results, _ := agent.snap()
	for _, res := range results {
		if res.Err != "" {
			t.Fatalf("turn %d tool %s failed: %s", res.Turn, res.Tool, res.Err)
		}
	}
}

func journeyToolCalled(agent *journeyRouterAgent, tool string) bool {
	_, results, _ := agent.snap()
	for _, res := range results {
		if res.Tool == tool {
			return true
		}
	}
	return false
}

func journeyRequireNoErr(t *testing.T, err error, label string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}
