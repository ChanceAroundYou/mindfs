package kanban

import (
	"errors"
	"strings"
)

var ErrWorkflowNodeSessionDetached = errors.New("workflow node session was explicitly detached; choose new_session or bind a session")

const workflowNodeSessionModeKey = "_mindfs_session_mode"

// effectiveWorkflowSessionStrategy 解析这次执行真正生效的首次会话策略。
//
// 显式绑定与 Router 的表态先于节点自己声明的策略；没人抢先时才用节点参数。
// Router 的 continue 不改策略 —— 它要的「当前会话」由 RunflowNode 已绑定的
// key 直接给出（plan §8.2），策略只在首次绑定时参与。
func effectiveWorkflowSessionStrategy(node WorkflowNode, binding SessionBinding, runflowNode RunflowNode) (SessionStrategy, string, error) {
	switch sessionModeForRunflowNode(runflowNode) {
	case RouterSessionModeNew:
		return SessionStrategyNew, "", nil
	}
	if detachedNodeSession(runflowNode) {
		return "", "", ErrWorkflowNodeSessionDetached
	}
	// session_binding 只剩「新建」和「指定 session_id」两种；后者由
	// effectiveWorkflowBoundSessionKey 直接给出 key。旧的 runflow_main 指的是
	// 「一轮 Run 共用的那条会话」，那条会话已经不存在（plan §8.1 只保留两种
	// 首次策略），所以它不再抢答策略，让位给节点自己声明的取值。
	if binding.Mode == SessionBindingNew {
		return SessionStrategyNew, "", nil
	}
	return WorkflowNodeSessionStrategy(node)
}

// builtinMainSessionJoin 把内置单节点 Workflow 并进任务主会话。
//
// 普通留言就是「在任务那条对话里接着说」，所以内置节点必须落在 MainSessionKey 上。
// 这是执行期的显式 specified_session，不写进定义：主会话 key 只有跑起来才知道，
// 也不是用户能在图里选的取值。返回的 optional 表示「有就用」—— 主会话被删时新建
// 一条，而不是让任务彻底不能留言。
//
// 只在节点还没绑定会话、且本轮没有显式要求新会话时生效：已经绑定过就用当前那条
// （plan §8.2），Router 明说要新开会话也不抢答。
func builtinMainSessionJoin(run *Runflow, task Task, runflowNode RunflowNode) (SessionStrategy, string, bool) {
	if !IsBuiltInWorkflowID(run.WorkflowID) || strings.TrimSpace(runflowNode.SessionKey) != "" {
		return "", "", false
	}
	if sessionModeForRunflowNode(runflowNode) == RouterSessionModeNew {
		return "", "", false
	}
	key := strings.TrimSpace(task.MainSessionKey)
	if key == "" {
		// 任务还没有主会话：没有可并入的目标，按默认新建（随后由
		// EnsureTaskMainSession 把它立为主会话）。
		return "", "", false
	}
	return SessionStrategySpecified, key, true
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
