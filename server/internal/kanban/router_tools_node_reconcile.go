package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// reconcileNodeStateTool 把 Run 投影校正回 NodeRun 行事实。
//
// 读侧已经行优先（effectiveNodeStatus），所以这个工具不是「让 Router 看见真相」，
// 而是把投影本身对齐：投影只在节点收尾时写，attempt 开始不写它，于是一整段执行期
// 里投影停在上一次结论上。改变执行仍然只能走 cancel / retry / restore /
// set_node_status —— 这个工具一行 NodeRun 都不碰。
func (e *routerToolEnv) reconcileNodeStateTool(obs *SupervisionObservation) RouterToolSpec {
	description := "把这一轮 Run 的节点投影（node_states）校正回 NodeRun 执行事实。只改投影：不重跑节点、不改任务状态、不动执行。" +
		"节点在跑的那段时间投影会停在上一次结论上（例如投影 pending、行其实 running），需要让下游按事实判断时才用它。" +
		"要改变执行请用 router_retry_node / router_cancel_node / router_restore_node / router_set_node_status。"
	return RouterToolSpec{
		Name:        "router_reconcile_node_state",
		Description: description,
		Object:      RouterToolNode,
		Action:      "reconcile_node_state",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id": map[string]any{"type": "string"},
			"reason":  map[string]any{"type": "string", "minLength": 1},
		}, []string{"reason"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID string `json:"node_id"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if obs == nil {
				return "", errNoSupervisionTurn("router_reconcile_node_state")
			}
			reason := strings.TrimSpace(args.Reason)
			if reason == "" {
				return "", fmt.Errorf("reason required: say why the projection needs aligning to the run facts")
			}
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID != "" {
				if !supervisionNodeKnown(obs, nodeID) {
					return "", fmt.Errorf("node %s is not a node of run %s; open nodes: %s", nodeID, obs.RunID, supervisionOpenNodeList(obs))
				}
			}
			return e.record(RouterAction{
				Kind:    RouterActionReconcileNodeState,
				NodeID:  nodeID,
				RunID:   obs.RunID,
				Purpose: "progress",
				Body:    truncateRouterText(reason, supervisionSummaryLimit),
			})
		},
	}
}

// supervisionNodeKnown 报这个节点在不在本轮的开放节点里。投影校正是节点级动作，
// 目标必须是这一轮的节点；不在的话直接说清楚，别让 apply 阶段去猜。
func supervisionNodeKnown(obs *SupervisionObservation, nodeID string) bool {
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].NodeID == nodeID {
			return true
		}
	}
	return false
}
