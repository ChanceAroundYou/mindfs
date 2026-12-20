package kanban

import (
	"strings"
)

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
