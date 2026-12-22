package kanban

import (
	"errors"
	"fmt"
	"strings"
)

// nodeAdminCardAction 把动作种映射回卡片上的工具名：目标工具面（24.3）把
// set_node_model 改名为 update_node、把 skip_node 并进 cancel_node，卡片动作
// 表跟着改了名，但动作种（内部词汇）不变 —— 校验按新名字查卡片。
func nodeAdminCardAction(kind RouterActionKind) string {
	switch kind {
	case RouterActionSetNodeModel:
		return "update_node"
	case RouterActionSkipNode:
		return "cancel_node"
	default:
		return string(kind)
	}
}

// validateNodeAdminAction 在 apply 前再判一次节点级动作：卡片是当轮快照，
// 工具到 apply 之间状态可能已经变了（节点跑起来了 / 已经被取消），所以这里按
// brief 重新取卡片、重新要求同一个动作仍然可用。
func validateNodeAdminAction(brief *SituationBrief, action RouterAction) error {
	if brief == nil || brief.LatestRun == nil || len(brief.LatestRun.Nodes) == 0 {
		return fmt.Errorf("%s needs node cards: 这一轮没有进行中的 Run", action.Kind)
	}
	nodeID := strings.TrimSpace(action.NodeID)
	if nodeID == "" {
		return fmt.Errorf("%s: node_id required", action.Kind)
	}
	for _, card := range brief.LatestRun.Nodes {
		if card.NodeID != nodeID {
			continue
		}
		return requireNodeAction(card, nodeAdminCardAction(action.Kind))
	}
	return fmt.Errorf("%s: unknown node %q", action.Kind, nodeID)
}

// validateSetNodeSessionAction 是 set_node_session（G-ZM P1.3）的动作级校验：
// 节点卡片必须仍允许该动作（失败/未定状态）、目标会话非空、同轮至多一次。
// 会话是否真属本任务在 apply 阶段由存储层关联集再判一次。
func validateSetNodeSessionAction(brief *SituationBrief, action RouterAction, actions []RouterAction) error {
	if err := validateNodeAdminAction(brief, action); err != nil {
		return err
	}
	operation, err := normalizeNodeSessionOperation(action.SessionOperation)
	if err != nil {
		return err
	}
	if (operation == SessionOpBind || operation == SessionOpRestore) && strings.TrimSpace(action.BoundSessionKey) == "" {
		return errors.New("set_node_session session_key required")
	}
	binds := 0
	for _, other := range actions {
		if other.Kind == RouterActionSetNodeSession {
			binds++
		}
	}
	if binds > 1 {
		return errors.New("at most one set_node_session per turn")
	}
	return nil
}
