package mindfs

// 事件回合权威与来源无关（计划二十四章 / S1/S7）：scheduled_check、worker_request、
// 无 Run 的 turn_settled 没有监管块也能用事实允许的监管工具，与用户回合同等；
// 拒绝只基于任务/Run/节点事实与权限策略，不再是「本回合没有监管块」或
// 「brief 里没有 workflow 目录」这种来源话术。workflow 目录的存在性按真实库判定
// （knowsWorkflow），不按 brief 快照代理。

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// insertBareEvent 插入一条不带 RunID 的事件（巡检类事件的真实形态：任务级、
// 不绑定 Run）。addEvent 会把空 RunID 补成 run-<turnID>，这里绕开它。
func insertBareEvent(t *testing.T, f *coordinateFixture, ev RouterEvent) RouterEvent {
	t.Helper()
	inserted, _, err := f.events.InsertEvent(context.Background(), ev)
	must(t, err, "InsertEvent(%s)", ev.TurnID)
	return inserted
}

// scheduled_check 回合没有监管块，但任务有真实的 Run：resume_node 走完整链路
// （工具收集 → 校验 → apply）唤醒它，而不是被「没有监管块」拒掉。
func TestScheduledCheckTurnResumesRunFromTaskFacts(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	resumer := &fakeRunResumer{}
	f.svc.SetActivityRunResumer(resumer)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_resume_node", args: map[string]any{"reason": "预约检查发现没有进展，唤醒整轮"}},
	}
	ev := insertBareEvent(t, f, RouterEvent{
		RootID: f.root.ID, TaskID: "task-1", Kind: RouterEventScheduledCheck,
		InstanceKey: "sched-authority", TurnID: "sched-authority",
		// scheduled_check 的到期判据在 payload.due（见 routerEventDue）。
		PayloadJSON: `{"due":` + strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10) + `,"excerpt":"预约检查"}`,
		Status:      RouterEventPending,
	})
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)
	decision := f.waitDecision(t, "task-1", "sched-authority", RouterDecisionApplied)
	if len(decision.Actions) == 0 || decision.Actions[0].Kind != RouterActionResumeRun {
		t.Fatalf("actions = %v, want resume_run", routerActionKinds(decision.Actions))
	}
	if calls := resumer.snapshot(); len(calls) != 1 {
		t.Fatalf("wake calls = %v, want exactly one wake", calls)
	}
}

// worker_request 回合（升级请求，无 RunID、无监管块）同样能按任务事实唤醒 Run。
func TestWorkerRequestTurnResumesRunFromTaskFacts(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	resumer := &fakeRunResumer{}
	f.svc.SetActivityRunResumer(resumer)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_resume_node", args: map[string]any{"reason": "升级请求要求继续推进"}},
	}
	ev := insertBareEvent(t, f, RouterEvent{
		RootID: f.root.ID, TaskID: "task-1", Kind: RouterEventWorkerRequest,
		InstanceKey: "worker-authority", TurnID: "worker-authority",
		PayloadJSON: `{"requested_action":"resume_node","reason":"节点等不动了"}`,
		Status:      RouterEventPending,
	})
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)
	decision := f.waitDecision(t, "task-1", "worker-authority", RouterDecisionApplied)
	if len(decision.Actions) == 0 || decision.Actions[0].Kind != RouterActionResumeRun {
		t.Fatalf("actions = %v, want resume_run", routerActionKinds(decision.Actions))
	}
	if calls := resumer.snapshot(); len(calls) != 1 {
		t.Fatalf("wake calls = %v, want exactly one wake", calls)
	}
}

// 无 Run 的 turn_settled 回合：message_user 照常可用；resume_node 被拒，但拒绝
// 依据是任务事实（没有 Run 就没有可唤醒的对象），不是回合来源或监管块缺失。
func TestRunlessTurnSettledToolAuthority(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeRoute)
	f.stopLoop(t)
	cfg := RouterConfig{}.Normalized()
	ev := RouterEvent{
		RootID: f.root.ID, TaskID: "task-1", Kind: RouterEventTurnSettled,
		InstanceKey: "settled-authority", TurnID: "settled-authority",
		PayloadJSON: `{"summary":"这一轮结束了"}`, Status: RouterEventPending,
	}
	brief, err := BuildEventSituationBrief(context.Background(), f.store, ev, cfg)
	must(t, err, "BuildEventSituationBrief")
	if brief.Supervision != nil {
		t.Fatalf("supervision = %+v, want nil for a task with no run", brief.Supervision)
	}
	env := &routerToolEnv{
		store: f.store, service: f.svc, brief: brief,
		collector: newRouterTurnCollector(cfg), workflows: f.svc.Workflows,
	}

	// message_user 不需要任何 Run 事实：照常记录。
	say := toolByName(t, env, "router_message_user")
	if _, err := say.Handler(context.Background(), json.RawMessage(`{"body":"这一轮的结果已同步","purpose":"chat"}`)); err != nil {
		t.Fatalf("message_user on runless turn_settled: %v", err)
	}

	// resume_node 被拒 —— 事实型文案。
	resume := toolByName(t, env, "router_resume_node")
	_, err = resume.Handler(context.Background(), json.RawMessage(`{"reason":"试着唤醒"}`))
	if err == nil {
		t.Fatalf("resume_node on a task with no run must be rejected")
	}
	if !strings.Contains(err.Error(), "needs a workflow run") || strings.Contains(err.Error(), "supervision") {
		t.Fatalf("err = %v, want fact-based run requirement without supervision wording", err)
	}

	// 校验层同一口径：没有 Run 事实的 brief 上，监管动作被事实型拒绝。
	err = validateRouterActions(brief, []RouterAction{{Kind: RouterActionResumeRun, Seq: 0}}, cfg)
	if err == nil || !strings.Contains(err.Error(), "needs a runflow run") {
		t.Fatalf("validate err = %v, want fact-based run requirement", err)
	}
}

// 事件回合的 workflow 权威：brief 不带目录，但目录在库里 —— list_workflows 回源，
// edit_workflow 的 base_workflow_id 按真实条目判定，不存在才拒绝。
func TestEventTurnWorkflowCatalogAuthority(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeRoute)
	f.stopLoop(t)
	cfg := RouterConfig{}.Normalized()
	wfStore := NewWorkflowStoreAt(t.TempDir())
	wf, err := wfStore.SaveWorkflow(context.Background(), "", "", "复查", "tester", publishGraph())
	must(t, err, "SaveWorkflow")
	baseID := wf.ID
	ev := RouterEvent{
		RootID: f.root.ID, TaskID: "task-1", Kind: RouterEventScheduledCheck,
		InstanceKey: "catalog-authority", TurnID: "catalog-authority",
		PayloadJSON: `{"reason":"预约检查"}`, Status: RouterEventPending,
	}
	brief, err := BuildEventSituationBrief(context.Background(), f.store, ev, cfg)
	must(t, err, "BuildEventSituationBrief")
	if len(brief.Workflows) != 0 {
		t.Fatalf("brief workflows = %v, want cleared for event turns", brief.Workflows)
	}
	env := &routerToolEnv{
		store: f.store, service: f.svc, brief: brief,
		collector: newRouterTurnCollector(cfg), workflows: wfStore,
	}

	// list_workflows：brief 没有目录时回源，事件回合同样列得出来。
	list := toolByName(t, env, "router_list_workflows")
	raw, err := list.Handler(context.Background(), json.RawMessage(`{}`))
	must(t, err, "list_workflows")
	var out struct {
		Workflows []RouterBriefWorkflow `json:"workflows"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if len(out.Workflows) != 1 || out.Workflows[0].ID != baseID {
		t.Fatalf("workflows = %v, want the catalog entry %s", out.Workflows, baseID)
	}

	// edit_workflow 派生自真实条目：记录成功，不再因 brief 没目录被拒。
	// workflow_id 是新条目 id，base_workflow_id 是被派生的来源条目。
	edit := toolByName(t, env, "router_edit_workflow")
	baseArgs, _ := json.Marshal(map[string]any{
		"workflow_id": "review-variant", "base_workflow_id": baseID,
		"name": "复查变体", "scope": "project", "reason": "派生一份变体",
	})
	if _, err := edit.Handler(context.Background(), baseArgs); err != nil {
		t.Fatalf("edit_workflow with catalog base on event turn: %v", err)
	}
	actions := env.collector.snapshot()
	if len(actions) == 0 || actions[0].Kind != RouterActionSaveWorkflow || actions[0].DerivedFrom != baseID {
		t.Fatalf("actions = %v, want save_workflow derived from %s", actions, baseID)
	}

	// 目录里真没有这个条目才拒绝 —— 拒绝原因是条目不存在，不是 brief 缺目录。
	_, err = edit.Handler(context.Background(), json.RawMessage(`{"workflow_id":"ghost-target","base_workflow_id":"wf-ghost","name":"幽灵","scope":"project","reason":"不存在"}`))
	if err == nil || !strings.Contains(err.Error(), "wf-ghost") {
		t.Fatalf("err = %v, want rejection naming the missing workflow", err)
	}
}
