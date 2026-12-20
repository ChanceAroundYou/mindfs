package kanban

import (
	"fmt"
	"strings"
)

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
