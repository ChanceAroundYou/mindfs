package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// setNodeStatusTool 消除节点上的临时状态。unknown 不是终点，是「调度器不知道发生
// 了什么」：Router 的职责是先读节点会话、判清实际发生了什么，再把它定成真实结论。
// 与 restore_node 的分工写在工具描述里 —— 两者出路不同，选错就是重跑或漏结算。
func (e *routerToolEnv) setNodeStatusTool(obs *SupervisionObservation) RouterToolSpec {
	description := "把一个处于临时/异常状态的节点定到真实结论，消除 unknown 这类临时状态。" +
		"unknown 的含义是「调度器不知道发生了什么」，不是终点：先用 router_read_node_session 读那个节点的会话，" +
		"判清活到底干没干完，再用本工具定论。" +
		"status=queued 回到待调度重排（等价于 router_restore_node，下次 attempt 从头开始，不是续跑）；" +
		"status=success 表示活已经干完、只是结论没被记下来，下游节点会据此继续；" +
		"status=fail 确认为真失败；status=skipped 跳过。" +
		"unverified_nodes 是「节点已收尾但结论没被核对过」的那一档：读会话判清活干没干完，干完了定 success 让完成契约通过，没干完定 fail 再补做。只允许从 unverified/cancelled/unknown/fail 出发；活着的节点（queued/running/waiting_user）不能用本工具，" +
		"各有专门动词。reason 必填，要写清你在会话里读到了什么 —— 系统自己记录前状态与时间，不用你复述。"
	return RouterToolSpec{
		Name:        "router_set_node_status",
		Object:      RouterToolNode,
		Action:      "set_node_status",
		Description: description,
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id": map[string]any{"type": "string", "minLength": 1, "description": "supervision.unknown_nodes / cancelled_nodes / failed_nodes / unverified_nodes 里的 node_id"},
			"status":  map[string]any{"type": "string", "enum": []any{"queued", "success", "fail", "skipped"}, "description": "要定到的真实结论"},
			"reason":  map[string]any{"type": "string", "minLength": 1, "description": "必填；写清会话里读到了什么，据此下这个结论"},
		}, []string{"node_id", "status", "reason"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID string `json:"node_id"`
				Status string `json:"status"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if obs == nil {
				return "", errNoSupervisionTurn("router_set_node_status")
			}
			status := strings.TrimSpace(args.Status)
			if !settableNodeStatuses[status] {
				return "", fmt.Errorf("status %q is not settable (queued|success|fail|skipped)", args.Status)
			}
			reason := strings.TrimSpace(args.Reason)
			if reason == "" {
				return "", fmt.Errorf("reason required: 定论必须写清你从会话里读到了什么，否则这条改动不可核")
			}
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID == "" {
				return "", fmt.Errorf("node_id required; resolvable nodes: %s", supervisionResolvableNodeList(obs))
			}
			target, ok := supervisionResolvableNode(obs, nodeID)
			if !ok {
				return "", fmt.Errorf("node %s is not an unverified/cancelled/unknown/failed node of this run; resolvable nodes: %s", nodeID, supervisionResolvableNodeList(obs))
			}
			return e.record(RouterAction{
				Kind:      RouterActionSetNodeStatus,
				NodeRunID: target.NodeRunID,
				Reason:    target.NodeID,
				Status:    status,
				Body:      truncateRouterText(reason, supervisionSummaryLimit),
			})
		},
	}
}

// supervisionResolvableNode 在三个列表里找同一个节点。分开找而不是合并遍历：
// 三类节点在 brief 里本来就是分开的三块，报错时要能说出「它在哪一类」。
func supervisionResolvableNode(obs *SupervisionObservation, nodeID string) (*SupervisionNodeState, bool) {
	// unverified_nodes 也在里面：那一档节点状态是 success，此前不进可定论集合，
	// 于是「结论没被核对过」这条缺口 Router 一个动作都做不了，只能停下来等人。
	lists := [][]SupervisionNodeState{obs.UnknownNodes, obs.CancelledNodes, obs.FailedNodes, obs.UnverifiedNodes}
	for _, list := range lists {
		for i := range list {
			if list[i].NodeID == nodeID {
				return &list[i], true
			}
		}
	}
	return nil, false
}

func supervisionResolvableNodeList(obs *SupervisionObservation) string {
	var ids []string
	lists := [][]SupervisionNodeState{obs.UnknownNodes, obs.CancelledNodes, obs.FailedNodes, obs.UnverifiedNodes}
	for _, list := range lists {
		for i := range list {
			ids = append(ids, list[i].NodeID)
		}
	}
	if len(ids) == 0 {
		return "(none)"
	}
	return strings.Join(ids, ", ")
}
