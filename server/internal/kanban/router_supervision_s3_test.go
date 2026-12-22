package kanban

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// Router 主动监管 S3：放开 resume_run / escalate，并把直连回合纳入监管。
// 这些用例先于实现写（TDD），每一条都钉住一个「机器该不该动手」的判据。

// fakeRunResumer 记录唤醒请求，避免用例真去启动 driver 改库。
type fakeRunResumer struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeRunResumer) WakeRunflow(_ context.Context, rootID, taskID, cause string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, rootID+"/"+taskID+"/"+cause)
	return f.err
}

func (f *fakeRunResumer) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// stalledRunFixture 造一个「还有 open 节点、但会话没在回复」的 Run：resume_run
// 的合法场景。节点带会话键，探针由用例按需实现。
func stalledRunFixture(t *testing.T, mode RouterSupervisionMode) *coordinateFixture {
	t.Helper()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:        RouterModeCoordinate,
		IdleClose:   time.Hour,
		Supervision: RouterSupervisionConfig{Mode: mode},
	})
	f.stopLoop(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeRunning})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusRunning)
	f.addRunflowNode(t, RunflowNode{ID: "nr-1", RunID: "run-1", NodeID: "agent-1", Status: RunflowNodeRunning,
		SessionKey: "sess-idle", StartedAt: time.Now().Add(-10 * time.Minute)})
	return f
}

func (f *coordinateFixture) runStalledEvent(t *testing.T, turnID string) RouterEvent {
	t.Helper()
	return f.addEvent(t, RouterEvent{
		Kind: RouterEventRunStalled, RunID: "run-1", TurnID: turnID,
		UserActivityID: "uact-run-1", InstanceKey: turnID,
		PayloadJSON: `{"run_id":"run-1","task_id":"task-1","node_run_id":"nr-1"}`,
	})
}

// 行为：on 下 resume_run 真的把唤醒请求交给 Run 的 single-flight 入口，决策 applied。
// （resume_runflow 已并进 router_resume_node：不给 node_id 就是整轮唤醒一档。）
func TestSupervisionResumeRunWakesStalledRun(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	resumer := &fakeRunResumer{}
	f.svc.SetActivityRunResumer(resumer)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_resume_node", args: map[string]any{"reason": "节点没有推进"}},
	}
	ev := f.runStalledEvent(t, "resume-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)
	calls := resumer.snapshot()
	if len(calls) != 1 || calls[0] != f.root.ID+"/task-1/"+supervisionResumeReason {
		t.Fatalf("wake calls = %v", calls)
	}
	decision, err := NewRouterStore(f.store.db).DecisionByTurn(context.Background(), "task-1", "resume-turn")
	must(t, err, "DecisionByTurn")
	if decision.Status != RouterDecisionApplied {
		t.Fatalf("decision status = %q, want applied", decision.Status)
	}
}

// 行为：节点在回复时也允许「唤醒」—— 自由度改造后由 Router 自行决定是否继续，
// 不再以会话空闲为门槛。
func TestSupervisionResumeRunAllowedWhileNodeReplying(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.svc.SetSessionRunningProbe(func(key string) bool { return key == "sess-idle" })
	resumer := &fakeRunResumer{}
	f.svc.SetActivityRunResumer(resumer)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_resume_node", args: map[string]any{"reason": "看起来卡了"}},
	}
	ev := f.runStalledEvent(t, "resume-busy-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)
	calls := resumer.snapshot()
	if len(calls) != 1 || calls[0] != f.root.ID+"/task-1/"+supervisionResumeReason {
		t.Fatalf("wake calls = %v, want exactly one wake", calls)
	}
}

// 行为：证据不确定（unknown）时 resume 也允许 —— 确认门槛已移除，唤醒由 Router 决定。
func TestSupervisionResumeRunAllowedDespiteUncertainFailure(t *testing.T) {
	f := supervisionFixture(t, RouterSupervisionOn)
	resumer := &fakeRunResumer{}
	f.svc.SetActivityRunResumer(resumer)
	f.saveStates(t, "run-1", map[string]string{"agent-1": RunflowNodePending, "agent-2": RunflowNodeRunning})
	// 唯一 Node 模型：recovery-required 复用既有行（就地改状态），不另建行。
	f.addRunflowNode(t, RunflowNode{ID: "nr-1", RunID: "run-1", NodeID: "agent-1", Status: RunflowNodePending,
		PendingReason: RunflowNodePendingReasonRecoveryRequired,
		Output:        map[string]any{"worktree_error": "merge conflict while closing"}})
	f.addRunflowNode(t, RunflowNode{ID: "nr-open", RunID: "run-1", NodeID: "agent-2", Status: RunflowNodeRunning,
		SessionKey: "sess-idle", StartedAt: time.Now().Add(-10 * time.Minute)})
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_resume_node", args: map[string]any{"reason": "继续"}},
	}
	ev := f.addEvent(t, RouterEvent{
		Kind: RouterEventRunStalled, RunID: "run-1", TurnID: "resume-uncertain-turn",
		UserActivityID: "uact-run-1", InstanceKey: "resume-uncertain-turn",
		PayloadJSON: `{"run_id":"run-1","task_id":"task-1","node_run_id":"nr-open"}`,
	})
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)
	calls := resumer.snapshot()
	if len(calls) != 1 {
		t.Fatalf("wake calls = %v, want exactly one wake", calls)
	}
}

// router_escalate 已随计划 24.4 删除：监管里「交给用户拍板」由 router_ask_user
// （问题卡 + 等用户）与 router_message_user + severity（可见提醒）覆盖；escalate
// 动作不再有工具入口，构造校验仍由 TestSupervisionResumeValidationGuards 钉住，
// shadow 无副作用的通用性质由 TestSupervisionShadowRecordsWithoutSideEffects 钉住。

// 校验层的独立守卫：工具会先挡一次，但重放/手工构造的动作仍然必须过这里。
func TestSupervisionResumeValidationGuards(t *testing.T) {
	cfg := RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}}
	cases := []struct {
		name  string
		brief *SituationBrief
		act   RouterAction
		want  string
	}{
		{
			// 拒绝依据是任务事实（没有 Run 就没有可唤醒的对象），不是回合来源。
			name:  "no run facts",
			brief: &SituationBrief{},
			act:   RouterAction{Kind: RouterActionResumeRun},
			want:  "needs a runflow run",
		},
		{
			name:  "no open nodes",
			brief: &SituationBrief{Supervision: &SupervisionObservation{}},
			act:   RouterAction{Kind: RouterActionResumeRun},
			want:  "no open nodes",
		},
		{
			name:  "escalate needs a summary",
			brief: &SituationBrief{Supervision: &SupervisionObservation{}},
			act:   RouterAction{Kind: RouterActionEscalate},
			want:  "summary required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSupervisionActions(tc.brief, []RouterAction{tc.act}, cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want mention of %q", err, tc.want)
			}
		})
	}
}
