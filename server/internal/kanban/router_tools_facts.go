package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 目标工具面（计划 24.3）补上的只读事实工具：回合消息只带近期活动摘录与监管
// 预算，任务、workflow 目录、节点的权威事实在上下文里缺席，模型只能凭摘录或
// 旧摘要行动。这三个工具把 brief 已有的结构化事实开成按需读取，不新增写入路径。
//
// 从 router_tools_specs.go 拆出（硬线 500）：registry 本体已到 448 行。

// inspectTaskTool 报任务级事实：名称、状态、工作区与主会话绑定，外加最新一轮
// Run 的结果（outcome 与 task.status 是两个事实，见 RouterBriefRun 注释）。
func (e *routerToolEnv) inspectTaskTool() RouterToolSpec {
	return RouterToolSpec{
		Name:    "router_inspect_task",
		Object:  RouterToolTask,
		Action:  "inspect_task",
		Description: "查看任务当前事实：名称、状态、工作区与主会话绑定，以及最新一轮 Run 的结果" +
			"（outcome、节点小结、失败与等待节点）。决定 complete_task / schedule_check 之前先看这里，" +
			"不要只凭回合消息里的活动摘录下结论。",
		Class:       RouterToolRead,
		InputSchema: objectSchema(map[string]any{}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			if e.brief == nil {
				return "", errors.New("inspect_task: 本回合没有任务简报")
			}
			out := map[string]any{"task": e.brief.Task}
			if run := routerBriefActionRun(e.brief); run != nil {
				out["run"] = map[string]any{
					"id":                 run.ID,
					"status":             run.Status,
					"outcome":            run.Outcome,
					"version":            run.Version,
					"node_summary":       run.NodeSummary,
					"failed_nodes":       run.FailedNodes,
					"waiting_user_nodes": run.WaitingUserNodes,
				}
			}
			return marshalRouterToolJSON(out)
		},
	}
}

// listWorkflowsTool 报「本任务可用的 workflow 目录」——start_runflow 的
// workflow_id 只能从这里选（knowsWorkflow 同一口径）。事件回合的 brief 不附
// 目录，但目录在库里：brief 为空时回源 WorkflowStore，任何回合同等可列。
func (e *routerToolEnv) listWorkflowsTool() RouterToolSpec {
	return RouterToolSpec{
		Name:    "router_list_workflows",
		Object:  RouterToolWorkflow,
		Action:  "list_workflows",
		Description: "列出本任务可用的 workflow 目录：router_start_runflow(workflow_id=...) 只能从这里选。" +
			"首轮消息已附清单；之后要重看（例如 edit_workflow 发布之后）再调它。事件回合直接读目录，同样可用。",
		Class:       RouterToolRead,
		InputSchema: objectSchema(map[string]any{}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			if e.brief == nil {
				return "", errors.New("list_workflows: 本回合没有任务简报")
			}
			workflows := e.brief.Workflows
			if len(workflows) == 0 && e.workflows != nil {
				workflows = briefWorkflows(context.Background(), e.workflows)
			}
			if workflows == nil {
				workflows = []RouterBriefWorkflow{}
			}
			return marshalRouterToolJSON(map[string]any{"workflows": workflows})
		},
	}
}

// inspectNodeTool 报一个节点的当前信息与可用操作。与 router_inspect_runflow
// 的节点详情互补：那边给执行事实（attempt / 产出 / 会话键），这边给 brief 卡片
// 的「现在允许对它做什么」（actions），监管档里的水位也一并报出来。
func (e *routerToolEnv) inspectNodeTool() RouterToolSpec {
	return RouterToolSpec{
		Name:    "router_inspect_node",
		Object:  RouterToolNode,
		Action:  "inspect_node",
		Description: "查看一个节点的当前信息与可用操作：状态、尝试次数、模型档、摘要、会话绑定，" +
			"以及这个节点现在允许的动作（resume_node / cancel_node / update_node 等）。" +
			"执行细节与转录用 router_inspect_runflow(view=graph|evidence, node_id=...) 和 router_read_node_session。",
		Class: RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"node_id": map[string]any{"type": "string", "minLength": 1, "description": "节点 id（brief 节点卡或 open_nodes 里的 node_id）"},
		}, []string{"node_id"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID string `json:"node_id"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID == "" {
				return "", errors.New("node_id required")
			}
			if e.brief == nil {
				return "", errors.New("inspect_node: 本回合没有任务简报")
			}
			card, ok := routerBriefNodeCard(e.brief, nodeID)
			if !ok {
				return "", fmt.Errorf("node %s is not in this task's run; nodes: %s",
					nodeID, routerBriefNodeIDList(e.brief, e.supervisionObservation()))
			}
			out := map[string]any{"node": card}
			if state, category := supervisionNodeState(e.supervisionObservation(), nodeID); state != nil {
				out["supervision"] = map[string]any{"category": category, "state": state}
			}
			return marshalRouterToolJSON(out)
		},
	}
}

// supervisionNodeState 在观测块的各节点档里找这个节点，报它当前属于哪一档。
// 找不到（比如 pending 节点不进 open_nodes）返回 nil，调用方只报卡片事实。
func supervisionNodeState(obs *SupervisionObservation, nodeID string) (*SupervisionNodeState, string) {
	if obs == nil {
		return nil, ""
	}
	categories := []struct {
		category string
		nodes    []SupervisionNodeState
	}{
		{"open", obs.OpenNodes},
		{"failed", obs.FailedNodes},
		{"unknown", obs.UnknownNodes},
		{"cancelled", obs.CancelledNodes},
		{"unverified", obs.UnverifiedNodes},
		{"evidence_failed", obs.EvidenceFailedNodes},
	}
	for _, category := range categories {
		for i := range category.nodes {
			if category.nodes[i].NodeID == nodeID {
				return &category.nodes[i], category.category
			}
		}
	}
	return nil, ""
}

func marshalRouterToolJSON(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}