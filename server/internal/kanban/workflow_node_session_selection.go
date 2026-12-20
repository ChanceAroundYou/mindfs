package kanban

import "strings"

const workflowNodeSessionModeKey = "_mindfs_session_mode"

// workflowSessionPolicyFor maps an explicit session binding to the node's reuse
// policy. session_id bindings are resolved by the app adapter before policy use.
func workflowSessionPolicyFor(node WorkflowNode, binding SessionBinding) string {
	switch binding.Mode {
	case SessionBindingNew:
		return SessionReuseAlwaysNew
	case SessionBindingRunflowMain:
		return SessionReuseRun
	}
	return WorkflowNodeSessionPolicy(node)
}

func effectiveWorkflowSessionPolicy(node WorkflowNode, binding SessionBinding, runflowNode RunflowNode) string {
	if detachedNodeSession(runflowNode) {
		return SessionReuseAlwaysNew
	}
	switch sessionModeForRunflowNode(runflowNode) {
	case RouterSessionModeNew:
		return SessionReuseAlwaysNew
	case RouterSessionModeContinue:
		return SessionReusePerNode
	}
	return workflowSessionPolicyFor(node, binding)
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
