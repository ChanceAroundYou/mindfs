package kanban

import (
	"fmt"
	"strings"
)

// SessionStrategy 是 Agent 节点首次建立会话绑定时用的策略：只决定「这个节点
// 第一次要不要新建会话、绑到哪条」，不决定会话之后的生命周期。
//
// 只有首次绑定用到它：节点已经有绑定的会话时，继续、重试、恢复都用当前那条
// （plan 2026-12-19 §8.2），策略不参与。
//
// 它是 string 的别名而不是新类型：策略值住在 node.params 这个 map[string]any
// 里，别的类型会让 `v.(string)` 断言静默失败，节点声明就被当成没写。
type SessionStrategy = string

const (
	// SessionStrategyNew 首次绑定一条新会话。未配置时就是它 —— 每个节点实例
	// 用自己的会话，名字带节点名，同一轮里各节点互不干扰。
	SessionStrategyNew SessionStrategy = "new_session"
	// SessionStrategySpecified 首次绑定到 specified_session_key 指名的已有会话。
	// 多节点共享一条会话就靠几个节点各自 specified_session 到同一个 key。
	SessionStrategySpecified SessionStrategy = "specified_session"

	// 以下是显式的共享策略，语义不变，只是随类型改名：
	// SessionStrategyTaskMain 并入任务主会话；只有显式选择才允许，避免默认执行档
	// 把 worker 混进用户主线程。
	SessionStrategyTaskMain SessionStrategy = "task_main"
	// SessionStrategySameStage 复用同一 node + loop_path 最近绑定过的那条会话。
	SessionStrategySameStage SessionStrategy = "same_stage"
	// SessionStrategyRun 让同一轮 Run 的节点共用一条会话，一次工作流就是一段连续
	// 对话；要单独开对话的节点显式写 new_session / same_stage / task_main。
	SessionStrategyRun SessionStrategy = "run"
)

// 节点参数键。都在 node.params 上，与其他节点参数同一层。
const (
	WorkflowNodeSessionStrategyParam     = "session_strategy"
	WorkflowNodeSpecifiedSessionKeyParam = "specified_session_key"
)

// SessionStrategyValues 是校验用的允许值名单。顺序固定，错误文案按它拼。
func SessionStrategyValues() []string {
	return []string{
		string(SessionStrategyNew), string(SessionStrategySpecified),
		string(SessionStrategyTaskMain), string(SessionStrategySameStage), string(SessionStrategyRun),
	}
}

// ParseSessionStrategy 解析节点的首次会话策略。未配置落 SessionStrategyNew。
// 名字不认识就明确拒绝 —— 旧策略名（always_new / per_node）只存在于历史库与
// 历史文档里，运行期不做兼容别名。
//
// specified_session 必须带非空 specified_session_key：没有目标的绑定无法执行，
// 静默新建一条会话比失败更误导。new_session 忽略 specified_session_key。
func ParseSessionStrategy(node WorkflowNode) (SessionStrategy, string, error) {
	value := strings.TrimSpace(stringOfAny(node.Params[WorkflowNodeSessionStrategyParam]))
	key := strings.TrimSpace(stringOfAny(node.Params[WorkflowNodeSpecifiedSessionKeyParam]))
	if value == "" {
		return SessionStrategyNew, key, nil
	}
	switch SessionStrategy(value) {
	case SessionStrategyNew:
		// 新建就是不绑别人：给了键也不生效，避免「写了键却没绑」的假象。
		return SessionStrategyNew, "", nil
	case SessionStrategySpecified:
		if key == "" {
			return "", "", fmt.Errorf("node %s: %s=%s requires %s",
				node.ID, WorkflowNodeSessionStrategyParam, value, WorkflowNodeSpecifiedSessionKeyParam)
		}
		return SessionStrategySpecified, key, nil
	case SessionStrategyTaskMain, SessionStrategySameStage, SessionStrategyRun:
		return SessionStrategy(value), key, nil
	default:
		return "", "", fmt.Errorf("node %s: %s=%q is not allowed; allowed: %s",
			node.ID, WorkflowNodeSessionStrategyParam, value, strings.Join(SessionStrategyValues(), ", "))
	}
}

// SessionStrategyProblems 把非法策略与缺目标的 specified_session 收成编辑期
// 可报的位置，与 agent/model/effort 同一套 NodeParamProblem。
func SessionStrategyProblems(nodeID string, params map[string]any) []NodeParamProblem {
	var problems []NodeParamProblem
	value := strings.TrimSpace(stringParam(params, WorkflowNodeSessionStrategyParam))
	if value != "" && !paramValueAllowed(SessionStrategyValues(), value) {
		problems = append(problems, NodeParamProblem{
			NodeID: nodeID, Param: WorkflowNodeSessionStrategyParam,
			Value: value, Allowed: SessionStrategyValues(),
		})
	}
	if value == string(SessionStrategySpecified) && strings.TrimSpace(stringParam(params, WorkflowNodeSpecifiedSessionKeyParam)) == "" {
		problems = append(problems, NodeParamProblem{
			NodeID: nodeID, Param: WorkflowNodeSpecifiedSessionKeyParam,
		})
	}
	return problems
}
