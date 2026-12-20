package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// complete_task 动作与工具（Plan 2026-11-20 Task 4）：Router 唯一能宣告「这轮
// 做完了」的入口。动作只表达意图，收尾是否成立由证据门判定。

func completeTaskEnv(t *testing.T) (*routerToolEnv, func(summary string) (string, error)) {
	t.Helper()
	env := &routerToolEnv{
		brief:     &SituationBrief{Task: RouterBriefTask{ID: "task-1", Status: StatusWaitingUser}},
		collector: newRouterTurnCollector(RouterConfig{}),
	}
	tool := env.completeTaskTool()
	return env, func(summary string) (string, error) {
		raw, err := json.Marshal(map[string]any{"summary": summary, "reason": "契约四项全过"})
		must(t, err, "marshal args")
		return tool.Handler(context.Background(), raw)
	}
}

// 复审 Critical 2（工具侧）：动作必须把「决策发生时的那一轮 Run」带走。
// 只留 summary 的话，apply 阶段只能去问「现在最新是哪个 Run」，新一轮的证据
// 就会替旧决策背书。
func TestCompleteTaskToolBindsDecisionRun(t *testing.T) {
	cases := []struct {
		name  string
		brief *SituationBrief
		want  string
	}{
		{
			name: "event turn binds the event run",
			brief: &SituationBrief{
				Task:  RouterBriefTask{ID: "task-1", Status: StatusWaitingUser},
				Event: &RouterBriefEvent{ID: "ev-1", RunID: "run-event"},
			},
			want: "run-event",
		},
		{
			name: "user turn binds the latest run",
			brief: &SituationBrief{
				Task:      RouterBriefTask{ID: "task-1", Status: StatusWaitingUser},
				LatestRun: &RouterBriefRun{ID: "run-latest"},
			},
			want: "run-latest",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := &routerToolEnv{brief: tc.brief, collector: newRouterTurnCollector(RouterConfig{})}
			raw, err := json.Marshal(map[string]any{"summary": "做完了"})
			must(t, err, "marshal args")
			if _, err := env.completeTaskTool().Handler(context.Background(), raw); err != nil {
				t.Fatalf("handler: %v", err)
			}
			actions := env.collector.snapshot()
			if len(actions) != 1 {
				t.Fatalf("actions = %+v, want one", actions)
			}
			if actions[0].RunID != tc.want {
				t.Fatalf("action run id = %q, want %q", actions[0].RunID, tc.want)
			}
		})
	}
}

func TestCompleteTaskToolRecords(t *testing.T) {
	env, call := completeTaskEnv(t)
	tool := env.completeTaskTool()
	if tool.Name != "router_complete_task" {
		t.Fatalf("tool name = %q, want router_complete_task", tool.Name)
	}
	if tool.Class != RouterToolWrite {
		t.Fatalf("tool class = %q, want write", tool.Class)
	}

	res, err := call("三个文件改完，测试跑过")
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if !strings.Contains(res, "recorded") {
		t.Fatalf("handler result = %q, want recorded", res)
	}
	actions := env.collector.snapshot()
	if len(actions) != 1 || actions[0].Kind != RouterActionComplete {
		t.Fatalf("actions = %+v, want one complete_task", actions)
	}
	if actions[0].Summary != "三个文件改完，测试跑过" {
		t.Fatalf("summary = %q, want the recorded text", actions[0].Summary)
	}

	if _, err := call("   "); err == nil {
		t.Fatal("empty summary must be rejected")
	}
}

// 收口与另开执行同轮不再拦：2026-12-17 裁决移除了动作互斥（spec：不用细粒度
// 流程白名单或动作次数限制 Router 的流程选择）。
func TestCompleteTaskMayCombineWithExecution(t *testing.T) {
	brief := &SituationBrief{
		Task:      RouterBriefTask{ID: "task-1", Status: StatusWaitingUser},
		Workflows: []RouterBriefWorkflow{{ID: "wf-1", Name: "默认"}},
	}
	actions := []RouterAction{
		{Seq: 0, Kind: RouterActionComplete, Summary: "做完了"},
		{Seq: 1, Kind: RouterActionRunWorkflow, WorkflowID: "wf-1"},
	}
	if err := validateRouterActions(brief, actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("complete_task + run_workflow rejected: %v", err)
	}
}

func TestCompleteTaskRejectedWithOpenNodes(t *testing.T) {
	brief := &SituationBrief{
		Task: RouterBriefTask{ID: "task-1", Status: StatusRunning},
		ActiveExecution: &RouterBriefExecution{
			Kind:         "workflow",
			RunID:        "run-1",
			Status:       StatusRunning,
			CurrentNodes: []RouterBriefNode{{NodeID: "build", Status: RunflowNodeRunning}},
		},
	}
	err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionComplete, Summary: "做完了"}}, RouterConfig{}.Normalized())
	if err == nil {
		t.Fatal("validateRouterActions accepted completion while nodes are still running")
	}
}

// summary 必填保留；两条 complete_task 同轮不再拦（动作计数上限已按
// 2026-12-17 裁决移除，重复收口由 apply 层与证据门处理）。
func TestCompleteTaskRequiresSummary(t *testing.T) {
	brief := &SituationBrief{Task: RouterBriefTask{ID: "task-1", Status: StatusWaitingUser}}
	if err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionComplete}}, RouterConfig{}.Normalized()); err == nil {
		t.Fatal("complete_task without summary must be rejected")
	}
	two := []RouterAction{
		{Seq: 0, Kind: RouterActionComplete, Summary: "a"},
		{Seq: 1, Kind: RouterActionComplete, Summary: "b"},
	}
	if err := validateRouterActions(brief, two, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("two complete_task actions rejected: %v", err)
	}
}

func TestCompleteTaskRejectedOnTerminalTask(t *testing.T) {
	for _, status := range []string{StatusSuccess, StatusFail, StatusCancelled} {
		brief := &SituationBrief{Task: RouterBriefTask{ID: "task-1", Status: status}}
		err := validateRouterActions(brief, []RouterAction{{Kind: RouterActionComplete, Summary: "做完了"}}, RouterConfig{}.Normalized())
		if err == nil {
			t.Fatalf("complete_task accepted on terminal task (%s)", status)
		}
	}
}

func TestCompleteTaskAllowedInRuntimeEventTurn(t *testing.T) {
	brief := &SituationBrief{
		Task:  RouterBriefTask{ID: "task-1", Status: StatusWaitingUser},
		Event: &RouterBriefEvent{ID: "ev-1", Kind: string(RouterEventRunFailed)},
	}
	actions := []RouterAction{{Kind: RouterActionComplete, Summary: "做完了"}}
	if err := validateRuntimeEventActions(brief, actions, RouterConfig{}); err != nil {
		t.Fatalf("runtime event turn rejected complete_task: %v", err)
	}
}

func TestSuggestFinishEnumRemoved(t *testing.T) {
	brief := &SituationBrief{Task: RouterBriefTask{ID: "task-1", Status: StatusWaitingUser}}
	err := validateRouterActions(brief, []RouterAction{{Kind: "suggest_finish"}}, RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "invalid action kind") {
		t.Fatalf("suggest_finish = %v, want invalid action kind", err)
	}
}
