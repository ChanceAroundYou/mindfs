package kanban

// router_interrupt_node 与 router_send_to_node：Router 对下属 worker 节点的
// 两档处置权。单独成文件，与 cancel/answer/deliver 的既有文件并列。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// interruptNodeTool 只打断在跑节点的当前回合。
//
// 为什么必须独立于 router_cancel_node：取消是「这一格不要了」——打断 + 终止进程 +
// 落 cancelled，下游按跳过收敛。Router 常常只想让一条跑偏的 lane 先停手，再看
// 会话决定是定结论、改档还是重试。此前唯一的杠杆是取消，等于「想让方向不对的
// 节点停下来就只能把它判死」。
func (e *routerToolEnv) interruptNodeTool(obs *SupervisionObservation) RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_interrupt_node",
		Object: RouterToolNode,
		Action: "interrupt_node",
		Description: "打断一个正在运行的节点的当前回合：节点仍是 running，进程与 worktree 都不收掉。" +
			"用于「这一回合方向不对，先停手再决定」。要连进程一起收掉、让下游按跳过收敛，用 router_cancel_node。" +
			"打断后 SDK 可能报错也可能什么都不返回，那一行随后可能落 unknown —— 那时用 router_read_node_session 读它、再用 router_reconcile_node 校正投影或 router_resume_node 继续。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id": map[string]any{"type": "string", "minLength": 1, "description": "目标节点的图内 ID；必须是一个正在运行的节点"},
			"reason":  map[string]any{"type": "string", "description": "可选；写进打断账本与用户可见回执"},
		}, []string{"node_id"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID string `json:"node_id"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if obs == nil {
				return "", errNoSupervisionTurn("router_interrupt_node")
			}
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID == "" {
				return "", fmt.Errorf("node_id required; running nodes: %s", supervisionRunningNodeList(obs))
			}
			target, ok := supervisionRunningNode(obs, nodeID)
			if !ok {
				return "", fmt.Errorf("node %s is not a running node of this run; running nodes: %s", nodeID, supervisionRunningNodeList(obs))
			}
			return e.record(RouterAction{
				Kind:          RouterActionInterruptNode,
				RunflowNodeID: target.RunflowNodeID,
				Reason:        target.NodeID,
				Body:          truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit),
			})
		},
	}
}

// sendToNodeTool 是 Router 与节点通信的唯一入口：同一个工具覆盖在跑、排队、
// 失败待恢复、待答复等状态，由应用层按节点事实给出投递/排队/拒绝与修复指引。
func (e *routerToolEnv) sendToNodeTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_send_to_node",
		Object: RouterToolNode,
		Action: "send_to_node",
		Description: "把你要对节点说的话送进该节点。router_send_to_node 会按节点真实状态处理：" +
			"running 默认排队，mode=interrupt 先打断当前回合再送；pending/queued 入队并唤醒；" +
			"fail/unknown 先按原会话重试再送；success 需先 resume_node 显式重新打开，cancelled 需先恢复，" +
			"waiting_user 需用答复工具回答待答问题。可用 session_key 指定同一节点曾持有的历史会话；结果会说明已送达、已排队或为何送不到。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id":     map[string]any{"type": "string", "minLength": 1, "description": "目标节点的图内 ID"},
			"session_key": map[string]any{"type": "string", "description": "可选；指定该节点在本 Run 中的历史会话"},
			"body":        map[string]any{"type": "string", "minLength": 1, "description": "要送进节点会话的话"},
			"mode":        map[string]any{"type": "string", "enum": []string{"queue", "interrupt"}, "description": "可选；running 节点默认 queue，interrupt 表示先打断当前回合再送"},
			"reason":      map[string]any{"type": "string", "description": "可选；为什么送这句话"},
		}, []string{"node_id", "body"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID     string `json:"node_id"`
				SessionKey string `json:"session_key"`
				Body       string `json:"body"`
				Mode       string `json:"mode"`
				Reason     string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			body := strings.TrimSpace(args.Body)
			if body == "" {
				return "", fmt.Errorf("body required")
			}
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID == "" {
				return "", fmt.Errorf("node_id required; known nodes: %s", routerBriefNodeIDList(e.brief, e.supervisionObservation()))
			}
			mode := strings.TrimSpace(args.Mode)
			if mode == "" {
				mode = "queue"
			}
			if mode != "queue" && mode != "interrupt" {
				return "", fmt.Errorf("mode %q is invalid (want queue|interrupt)", mode)
			}
			obs := e.supervisionObservation()
			card, ok := routerBriefNodeCard(e.brief, nodeID)
			var target *SupervisionNodeState
			if obs != nil {
				target, _ = supervisionNodeByID(obs, nodeID)
			}
			if !ok && target == nil {
				return "", fmt.Errorf("node %s is not in this run; known nodes: %s", nodeID, routerBriefNodeIDList(e.brief, obs))
			}
			if ok && card.Kind != "" && card.Kind != NodeKindAgent {
				return "", fmt.Errorf("send_to_node cannot reach %s: a %s node has no agent session and no human approval flow（人工审批/MCP 动作请走审批流程）", nodeID, card.Kind)
			}
			if target != nil && target.NodeKind != "" && target.NodeKind != NodeKindAgent {
				return "", fmt.Errorf("send_to_node cannot reach %s: a %s node has no agent session and no human approval flow（人工审批/MCP 动作请走审批流程）", nodeID, target.NodeKind)
			}
			if ok {
				if err := sendToNodeStatusError(nodeID, card.Status, card.PendingReason); err != nil {
					return "", err
				}
			}
			if target != nil {
				if err := sendToNodeStatusError(nodeID, target.Status, target.PendingReason); err != nil {
					return "", err
				}
			}
			action := RouterAction{
				Kind:            RouterActionSendToNode,
				NodeID:          nodeID,
				BoundSessionKey: strings.TrimSpace(args.SessionKey),
				Body:            truncateRouterText(body, routerSendBodyLimit),
				Mode:            mode,
				Reason:          truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit),
			}
			if target != nil && target.RunflowNodeID != "" {
				action.RunflowNodeID = target.RunflowNodeID
			}
			return e.record(action)
		},
	}
}

func routerBriefNodeCard(brief *SituationBrief, nodeID string) (*RouterBriefNode, bool) {
	if brief == nil {
		return nil, false
	}
	scan := func(nodes []RouterBriefNode) (*RouterBriefNode, bool) {
		for i := range nodes {
			if nodes[i].NodeID == nodeID {
				return &nodes[i], true
			}
		}
		return nil, false
	}
	if brief.ActiveExecution != nil {
		if n, ok := scan(brief.ActiveExecution.CurrentNodes); ok {
			return n, true
		}
	}
	if brief.LatestRun != nil {
		if n, ok := scan(brief.LatestRun.Nodes); ok {
			return n, true
		}
	}
	if brief.EventRun != nil {
		if n, ok := scan(brief.EventRun.Nodes); ok {
			return n, true
		}
	}
	return nil, false
}

func routerBriefNodeIDList(brief *SituationBrief, obs *SupervisionObservation) string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if brief != nil {
		if brief.ActiveExecution != nil {
			for _, n := range brief.ActiveExecution.CurrentNodes {
				add(n.NodeID)
			}
		}
		if brief.LatestRun != nil {
			for _, n := range brief.LatestRun.Nodes {
				add(n.NodeID)
			}
		}
		if brief.EventRun != nil {
			for _, n := range brief.EventRun.Nodes {
				add(n.NodeID)
			}
		}
	}
	if obs != nil {
		for _, n := range obs.OpenNodes {
			add(n.NodeID)
		}
		for _, n := range obs.CompletedNodes {
			add(n.NodeID)
		}
	}
	if len(ids) == 0 {
		return "(none)"
	}
	return strings.Join(ids, ", ")
}

func supervisionNodeByID(obs *SupervisionObservation, nodeID string) (*SupervisionNodeState, bool) {
	if obs == nil {
		return nil, false
	}
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].NodeID == nodeID {
			return &obs.OpenNodes[i], true
		}
	}
	for i := range obs.CompletedNodes {
		if obs.CompletedNodes[i].NodeID == nodeID {
			return &obs.CompletedNodes[i], true
		}
	}
	return nil, false
}

// routerSendBodyLimit 是送进节点会话的话的长度上限。比留言投递更紧：这段文字会
// 直接进对方的上下文，不是给用户看的一句话。
const routerSendBodyLimit = 2000

// supervisionRunningNode 在 OpenNodes 里找正在运行的那一个。OpenNodes 混着
// queued / running / waiting_user 三种，打断与送话只认 running：前两者没有活回合，
// 第三者有专用动词 answer_ask。
func supervisionRunningNode(obs *SupervisionObservation, nodeID string) (*SupervisionNodeState, bool) {
	if obs == nil {
		return nil, false
	}
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].NodeID == nodeID && obs.OpenNodes[i].Status == RunflowNodeRunning {
			return &obs.OpenNodes[i], true
		}
	}
	return nil, false
}

func supervisionRunningNodeList(obs *SupervisionObservation) string {
	if obs == nil {
		return "(none)"
	}
	var ids []string
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].Status == RunflowNodeRunning {
			ids = append(ids, obs.OpenNodes[i].NodeID)
		}
	}
	if len(ids) == 0 {
		return "(none)"
	}
	return strings.Join(ids, ", ")
}

// sendToNodeStatusError 把 §6.3 的终态/待答拒绝转成可执行的修复指引。
// 「停在等待上」由 pending 行的诊断原因识别（waiting_user 状态已退休）。
func sendToNodeStatusError(nodeID, status, pendingReason string) error {
	status = strings.TrimSpace(status)
	if status == RunflowNodePending && workflowNodeAwaitingUser(pendingReason) {
		return fmt.Errorf("send_to_node cannot deliver to %s: the node is waiting for an Ask（无法投递）; answer the pending Ask with router_answer_ask using its ask_id/node_id", nodeID)
	}
	switch status {
	case RunflowNodeSuccess:
		return fmt.Errorf("send_to_node cannot deliver to %s: node is success; call router_resume_node with reopen=true first", nodeID)
	case RunflowNodeCancelled:
		return fmt.Errorf("send_to_node cannot deliver to %s: node is cancelled; restore it first with router_resume_node restore=true", nodeID)
	}
	return nil
}
