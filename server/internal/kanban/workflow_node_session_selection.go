package kanban

import "strings"

const workflowNodeSessionModeKey = "_mindfs_session_mode"

// effectiveWorkflowSessionStrategy 解析这次执行真正生效的首次会话策略。
//
// 显式绑定与 Router 的表态先于节点自己声明的策略；没人抢先时才用节点参数。
// Router 的 continue 不改策略 —— 它要的「当前会话」由 RunflowNode 已绑定的
// key 直接给出（plan §8.2），策略只在首次绑定时参与。
func effectiveWorkflowSessionStrategy(node WorkflowNode, binding SessionBinding, runflowNode RunflowNode) (SessionStrategy, string, error) {
	if detachedNodeSession(runflowNode) {
		// 解绑过的节点不沿用旧绑定：一律新建。
		return SessionStrategyNew, "", nil
	}
	switch sessionModeForRunflowNode(runflowNode) {
	case RouterSessionModeNew:
		return SessionStrategyNew, "", nil
	}
	switch binding.Mode {
	case SessionBindingNew:
		return SessionStrategyNew, "", nil
	case SessionBindingRunflowMain:
		return SessionStrategyRun, "", nil
	}
	return WorkflowNodeSessionStrategy(node)
}

func effectiveWorkflowBoundSessionKey(binding SessionBinding, runflowNode RunflowNode) string {
	if key := strings.TrimSpace(runflowNode.SessionKey); key != "" {
		return key
	}
	if detachedNodeSession(runflowNode) {
		return ""
	}
	return binding.SessionID
}

func sessionModeForRunflowNode(node RunflowNode) string {
	if node.Input == nil {
		return ""
	}
	mode, _ := node.Input[workflowNodeSessionModeKey].(string)
	return strings.TrimSpace(mode)
}

// Initial bindings are only consulted before the first attachment. A new
// session selected by the runner becomes authoritative once persisted.
func detachedNodeSession(n RunflowNode) bool {
	return strings.TrimSpace(n.SessionKey) == "" && (n.BindingVersion > 0 || sessionModeForRunflowNode(n) == RouterSessionModeNew)
}
