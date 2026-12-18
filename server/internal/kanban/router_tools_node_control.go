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
			"打断后 SDK 可能报错也可能什么都不返回，那一行随后可能落 unknown —— 那时用 router_read_node_session 读它、再用 router_set_node_status 定论。",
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
				Kind:      RouterActionInterruptNode,
				NodeRunID: target.NodeRunID,
				Reason:    target.NodeID,
				Body:      truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit),
			})
		},
	}
}

// sendToNodeTool 把 Router 自己写的话送进某个在跑节点的会话。
func (e *routerToolEnv) sendToNodeTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_send_to_node",
		Object: RouterToolNode,
		Action: "send_to_node",
		Description: "把你自己要说的话送进一个正在运行的节点的会话（不经过用户留言）。默认投给节点当前绑定会话；可用 session_key 指定本 Run 同一节点的历史会话。" +
			"router_deliver_to_active_run 投递的是**来源用户留言**的正文，只能转述、不能替你说话；本工具送的是这里写的 body。" +
			"会话在跑就直接推进去，推不进去排队等节点收尾。要回一个停在等你答复的节点，用 router_answer_waiting_node。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id":     map[string]any{"type": "string", "minLength": 1, "description": "目标节点的图内 ID；必须是一个正在运行且已有会话的节点"},
			"session_key": map[string]any{"type": "string", "description": "可选；指定该节点在本 Run 中的历史会话"},
			"body":        map[string]any{"type": "string", "minLength": 1, "description": "要送进会话的话"},
			"reason":      map[string]any{"type": "string", "description": "可选；为什么送这句话"},
		}, []string{"node_id", "body"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID     string `json:"node_id"`
				SessionKey string `json:"session_key"`
				Body       string `json:"body"`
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
				return "", fmt.Errorf("node_id required; running nodes: %s", supervisionRunningNodeList(e.supervisionObservation()))
			}
			obs := e.supervisionObservation()
			target, ok := supervisionRunningNode(obs, nodeID)
			if !ok {
				return "", fmt.Errorf("node %s is not a running node of this run; running nodes: %s", nodeID, supervisionRunningNodeList(obs))
			}
			return e.record(RouterAction{
				Kind:            RouterActionSendToNode,
				NodeRunID:       target.NodeRunID,
				BoundSessionKey: strings.TrimSpace(args.SessionKey),
				Body:            truncateRouterText(body, routerSendBodyLimit),
				Reason:          truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit),
			})
		},
	}
}

// routerSendBodyLimit 是送进节点会话的话的长度上限。比留言投递更紧：这段文字会
// 直接进对方的上下文，不是给用户看的一句话。
const routerSendBodyLimit = 2000

// supervisionRunningNode 在 OpenNodes 里找正在运行的那一个。OpenNodes 混着
// queued / running / waiting_user 三种，打断与送话只认 running：前两者没有活回合，
// 第三者有专用动词 answer_waiting_node。
func supervisionRunningNode(obs *SupervisionObservation, nodeID string) (*SupervisionNodeState, bool) {
	if obs == nil {
		return nil, false
	}
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].NodeID == nodeID && obs.OpenNodes[i].Status == NodeRunRunning {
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
		if obs.OpenNodes[i].Status == NodeRunRunning {
			ids = append(ids, obs.OpenNodes[i].NodeID)
		}
	}
	if len(ids) == 0 {
		return "(none)"
	}
	return strings.Join(ids, ", ")
}
