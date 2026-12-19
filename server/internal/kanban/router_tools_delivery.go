package kanban

import (
	"context"
	"fmt"
	"strings"
)

// deliverTargetError 是 deliver_to_active_run 的**前置**闸门。单活动节点时兼容
// 旧行为；多个活动节点时必须显式给 node_id 或 broadcast，不再隐式挑一个。
//
// 为什么必须在这里、而不是只靠回合结束后的 validateRouterActions：
// 校验拒绝会让整轮动作作废（早先还会回落旧路径另起一条 Run）—— 用户明明只是
// 回答了一个停住的节点，看到的却是整轮勘察被作废（2026-11-19
// task_2ea72d70e560f8e3：`input` 停在 waiting_user，留言「我希望是A」被判
// rejected 后 `run-be0aa…` 全 cancelled）。工具错误会
// 直接回给模型（session_open.go 的 ErrorResult 分支），模型当轮就能改口成
// say/ask_user，仍是一条正常决策。
//
// 0 个活动节点时要分辨两种「停在 waiting_user 的节点」，否则模型只会拿到
// 一句「没有目标」，无从向用户解释该点哪里：
//   - HumanGate：批准/驳回是专用动作（D4），普通留言不能绕过；
//   - Agent 节点以 blocked/silent 停住：模型声称需要用户拍板，重试该节点才会
//     带着答复重跑。
func (e *routerToolEnv) deliverTargetError(nodeID string, broadcast bool) error {
	// 运行期事件回合的 brief 不带活动节点：在这里解析投递目标只会得到「这一轮
	// 没有可投递目标」，而事件回合（如 worker_request）的投递体来自来源留言行。
	// 能不能投由校验层与 apply 层判，这里不抢先报错。
	if isRuntimeEventBrief(e.brief) {
		return nil
	}
	nodeID = strings.TrimSpace(nodeID)
	if nodeID != "" && broadcast {
		return fmt.Errorf("无法转交：node_id 与 broadcast 只能二选一 —— 指定单个节点，或显式广播给全部活动节点（消息不会被投递）")
	}
	var current []RouterBriefNode
	if e != nil && e.brief != nil && e.brief.ActiveExecution != nil {
		current = e.brief.ActiveExecution.CurrentNodes
	}
	if nodeID != "" {
		for _, node := range current {
			if node.NodeID != nodeID {
				continue
			}
			if node.SessionPresent {
				return nil
			}
			return fmt.Errorf("无法转交：节点 %q 还没有会话（可能仍在启动或进程刚刚重启），留言暂时投不出去；等节点恢复后可重发，或先 router_resume_node（消息不会被投递）", nodeID)
		}
		ids := make([]string, 0, len(current))
		for _, node := range current {
			ids = append(ids, node.NodeID)
		}
		return fmt.Errorf("无法转交：节点 %q 不是当前活动的 Agent 节点（当前活动节点：%s），请改用其中的 node_id（消息不会被投递）", nodeID, strings.Join(ids, "、"))
	}
	if broadcast {
		if len(current) == 0 {
			return fmt.Errorf("无法转交：当前没有正在执行的 Agent 节点，broadcast 没有投递目标（消息不会被投递）")
		}
		for _, node := range current {
			if !node.SessionPresent {
				return fmt.Errorf("无法转交：活动节点 %q 还没有会话，broadcast 要求每个活动节点都可投递（消息不会被投递）", node.NodeID)
			}
		}
		return nil
	}
	if len(current) == 1 {
		if current[0].SessionPresent {
			return nil
		}
		return fmt.Errorf("无法转交：活动 Agent 节点还没有会话（可能仍在启动或进程刚刚重启），留言暂时投不出去；等节点恢复后可重发，或先 router_resume_node（消息不会被投递）")
	}
	if len(current) > 1 {
		ids := make([]string, 0, len(current))
		for _, node := range current {
			ids = append(ids, node.NodeID)
		}
		return fmt.Errorf("无法转交：当前有 %d 个活动 Agent 节点（%s），留言不会隐式扇出；请用 node_id 指定目标，或设置 broadcast=true 显式广播（消息不会被投递）", len(current), strings.Join(ids, "、"))
	}
	switch stop := e.waitingStop(); stop {
	case "human_gate":
		return fmt.Errorf("无法转交：当前工作流正在等待你审批，普通留言不能替代批准/驳回（消息不会被投递）")
	case "agent_blocked":
		return fmt.Errorf("无法转交：当前没有正在执行的 Agent 节点，工作流停在一个等你答复的节点上；请改用 router_answer_waiting_node 把答复交给它（留言不会被投递）")
	case "agent_no_session":
		return fmt.Errorf("无法转交：工作流停在等你答复的 Agent 节点，但它还没有会话，留言暂时投不进去；请改用 router_answer_waiting_node 把答复交给它，或先 router_resume_node 重跑（留言不会被投递）")
	}
	return fmt.Errorf("无法转交：当前没有正在执行的 Agent 节点，留言没有投递目标（消息不会被投递）")
}

// waitingStop 判断「没有活动节点」时是不是停在某个需要用户处理的节点上。
// gate 优先：HumanGate 的专用动作是审批，哪怕旁边还停着一个 blocked 节点。
func (e *routerToolEnv) waitingStop() string {
	runBrief := routerBriefActionRun(e.brief)
	if e == nil || e.brief == nil || runBrief == nil {
		return ""
	}
	// 卡片已经是「每个节点最新一次尝试」的事实，比 Run 投影新；投影会停在
	// 上一轮的 waiting_user 上，正好是这条错误提示要避免的误判。
	if cards := runBrief.Nodes; len(cards) > 0 {
		blockedAgent := false
		for _, card := range cards {
			if card.Status != NodeRunWaitingUser {
				continue
			}
			switch card.Kind {
			case NodeKindHumanGate:
				return "human_gate"
			case NodeKindAgent:
				if !card.SessionPresent {
					return "agent_no_session"
				}
				blockedAgent = true
			}
		}
		if blockedAgent {
			return "agent_blocked"
		}
		return ""
	}
	if e.store == nil {
		return ""
	}
	run, err := e.store.WorkflowRunByID(context.Background(), runBrief.ID)
	if err != nil || run == nil {
		return ""
	}
	// 与卡片同口径：行优先、投影兜底，否则提示会指着上一轮的等待说话。
	nodeRuns, _ := e.store.ListWorkflowNodeRuns(context.Background(), run.ID)
	latest := latestNodeRunStatus(nodeRuns)
	blockedAgent := false
	for _, node := range run.Graph.Nodes {
		if effectiveNodeStatus(node.ID, run.NodeStates, latest[node.ID]) != NodeRunWaitingUser {
			continue
		}
		switch node.Kind {
		case NodeKindHumanGate:
			return "human_gate"
		case NodeKindAgent:
			blockedAgent = true
		}
	}
	if blockedAgent {
		return "agent_blocked"
	}
	return ""
}

// validateDeliverRecipient 在回合结束的重放校验里复刻工具层的目标语义：
// 显式 node_id 必须命中当前活动 Agent 节点，broadcast 要求每个目标都有会话；
// 两者都不写时只兼容恰好一个活动节点，绝不再隐式扇出。
func validateDeliverRecipient(brief *SituationBrief, action RouterAction) error {
	// 运行期事件回合由 validateRuntimeEventActions 整体拒绝 deliver；这里先放行，
	// 否则「活动节点不够」会掩盖那条上位规则给出的拒绝理由。
	if isRuntimeEventBrief(brief) {
		return nil
	}
	nodeID := strings.TrimSpace(action.NodeID)
	if nodeID != "" && action.Broadcast {
		return fmt.Errorf("deliver takes node_id or broadcast, not both")
	}
	var current []RouterBriefNode
	if brief != nil && brief.ActiveExecution != nil {
		current = brief.ActiveExecution.CurrentNodes
	}
	nodeIDs := func() string {
		ids := make([]string, 0, len(current))
		for _, node := range current {
			ids = append(ids, node.NodeID)
		}
		return strings.Join(ids, ", ")
	}
	if nodeID != "" {
		for _, node := range current {
			if node.NodeID != nodeID {
				continue
			}
			if !node.SessionPresent {
				return fmt.Errorf("deliver target %q has no session yet", nodeID)
			}
			return nil
		}
		return fmt.Errorf("deliver target %q is not an active agent node (active: %s); use node_id or broadcast=true", nodeID, nodeIDs())
	}
	if action.Broadcast {
		if len(current) == 0 {
			return fmt.Errorf("deliver broadcast needs at least one active agent node")
		}
		var missing []string
		for _, node := range current {
			if !node.SessionPresent {
				missing = append(missing, node.NodeID)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("deliver broadcast target %q has no session; every active node must be deliverable", strings.Join(missing, ", "))
		}
		return nil
	}
	if len(current) == 0 {
		return fmt.Errorf("deliver needs an active agent node")
	}
	if len(current) > 1 {
		return fmt.Errorf("%d active agent nodes (%s); deliver needs node_id or broadcast=true", len(current), nodeIDs())
	}
	if !current[0].SessionPresent {
		return fmt.Errorf("deliver target %q has no session yet", current[0].NodeID)
	}
	return nil
}
