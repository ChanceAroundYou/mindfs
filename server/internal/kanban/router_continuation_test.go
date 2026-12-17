package kanban

import "testing"

// 用户裁定（2026-12-12）：彻底放开 workflow 新建/修改。save_workflow 与
// patch_run 不再只限 worker_request 回合，任何运行期事件回合都能直接发。
func TestRuntimeEventAllowsWorkflowAuthoring(t *testing.T) {
	base := &SituationBrief{
		Task:    RouterBriefTask{Status: StatusWaitingUser},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerRunSettled},
		Event:   &RouterBriefEvent{Kind: string(RouterEventRunSettled)},
		LatestRun: &RouterBriefRun{ID: "run-1"},
	}
	for _, action := range []RouterAction{
		{Kind: RouterActionSaveWorkflow, WorkflowID: "wf-1"},
		{Kind: RouterActionPatchRun, RunID: "run-1"},
	} {
		if err := validateRuntimeEventActions(base, []RouterAction{action}, RouterConfig{}); err != nil {
			t.Fatalf("%s rejected on run_settled: %v", action.Kind, err)
		}
	}
}

func TestCheckpointTurnAllowsContinuationWithGuards(t *testing.T) {
	base := &SituationBrief{
		Task:    RouterBriefTask{Status: StatusWaitingUser},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerTurnSettled},
		Event:   &RouterBriefEvent{Kind: string(RouterEventTurnSettled)},
	}
	for _, action := range []RouterAction{
		{Kind: RouterActionMessageAgent, Body: "继续"},
		{Kind: RouterActionRunWorkflow, WorkflowID: "wf-1"},
	} {
		if err := validateRuntimeEventActions(base, []RouterAction{action}, RouterConfig{}); err != nil {
			t.Fatalf("%s rejected on checkpoint: %v", action.Kind, err)
		}
	}
	paused := *base
	paused.Task.Status = StatusPaused
	if err := validateRuntimeEventActions(&paused, []RouterAction{{Kind: RouterActionMessageAgent, Body: "继续"}}, RouterConfig{}); err == nil {
		t.Fatal("paused task accepted continuation")
	}
	stale := *base
	stale.Trigger = RouterBriefTrigger{Kind: RouterTriggerRunSettled, Ref: "run-old"}
	stale.Event = &RouterBriefEvent{Kind: string(RouterEventRunSettled)}
	stale.LatestRun = &RouterBriefRun{ID: "run-new"}
	if err := validateRuntimeEventActions(&stale, []RouterAction{{Kind: RouterActionRunWorkflow, WorkflowID: "wf-1"}}, RouterConfig{}); err == nil {
		t.Fatal("stale run_settled accepted continuation")
	}
	heartbeat := *base
	heartbeat.Trigger = RouterBriefTrigger{Kind: RouterTriggerKind("turn_heartbeat")}
	heartbeat.Event = &RouterBriefEvent{Kind: "turn_heartbeat"}
	if err := validateRuntimeEventActions(&heartbeat, []RouterAction{{Kind: RouterActionMessageAgent, Body: "继续"}}, RouterConfig{}); err == nil {
		t.Fatal("heartbeat accepted continuation")
	}
	// direct_stalled 常量已随直连执行器删除；字面量钉住「旧 trigger kind 不获得
	// 续聊权」——闸门对未知 kind 一律拒绝。
	for _, kind := range []RouterTriggerKind{RouterTriggerRunStalled, RouterTriggerKind("direct_stalled")} {
		stalled := *base
		stalled.Trigger = RouterBriefTrigger{Kind: kind}
		stalled.Event = &RouterBriefEvent{Kind: string(kind)}
		if err := validateRuntimeEventActions(&stalled, []RouterAction{{Kind: RouterActionMessageAgent, Body: "继续"}}, RouterConfig{}); err == nil {
			t.Fatalf("%s accepted continuation", kind)
		}
	}
}

func TestNoUserActivityContinuationGate(t *testing.T) {
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerTurnSettled), RouterActionMessageAgent) {
		t.Fatal("turn_settled should allow message_agent")
	}
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerRunSettled), RouterActionRunWorkflow) {
		t.Fatal("run_settled should allow run_workflow")
	}
	if routeActionAllowedWithoutUserActivity("turn_heartbeat", RouterActionMessageAgent) {
		t.Fatal("heartbeat should not allow message_agent")
	}
	if !routeActionAllowedWithoutUserActivity("turn_heartbeat", RouterActionSay) {
		t.Fatal("heartbeat should allow a timeline say")
	}
	if routeActionAllowedWithoutUserActivity(string(RouterTriggerRunStalled), RouterActionMessageAgent) {
		t.Fatal("run_stalled should not allow message_agent")
	}
	if routeActionAllowedWithoutUserActivity(string(RouterTriggerKind("direct_stalled")), RouterActionRunWorkflow) {
		t.Fatal("direct_stalled should not allow run_workflow")
	}
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerTurnSettled), RouterActionSay) {
		t.Fatal("say should stay allowed")
	}
}
