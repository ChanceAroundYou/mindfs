package kanban

import (
	"fmt"
	"strings"

	"mindfs/internal/dispatch"
)

// ResolveNodeAgentProfile 把 agent=auto 解成真实 agent：auto 的语义是「由 model
// 决定起哪个 agent」，所以解引用查的是 model 的 manifest 归属。
//
// 解不出来显式报错，不静默回落默认 agent —— 静默回落会把「模型选错」变成
// 「悄悄换了个 agent 跑」，那正是 9b1df7d9 的教训。
func ResolveNodeAgentProfile(profile WorkflowNodeAgentProfile) (WorkflowNodeAgentProfile, error) {
	if !strings.EqualFold(strings.TrimSpace(profile.Agent), NodeAgentAuto) {
		return profile, nil
	}
	agent, ok := dispatch.ResolveAgent(profile.Model)
	if !ok {
		model := strings.TrimSpace(profile.Model)
		if model == "" {
			return profile, fmt.Errorf("node agent %q needs a concrete model: without one there is nothing to resolve the agent from", NodeAgentAuto)
		}
		return profile, fmt.Errorf("node agent %q cannot serve model %q: no manifest agent owns it; name the agent instead", NodeAgentAuto, model)
	}
	profile.Agent = agent
	profile.Harness = agent
	return profile, nil
}

// ResolveNodeAgent 是只关心 agent 名的入口：Router 侧要回答「这个节点会起谁」。
func ResolveNodeAgent(profile WorkflowNodeAgentProfile) (string, error) {
	resolved, err := ResolveNodeAgentProfile(profile)
	if err != nil {
		return "", err
	}
	return resolved.Agent, nil
}

// frozenExecutionProfile 是执行真正用的档：行上冻结了 Connector 就按行执行，
// 没冻过时就地解引用 agent=auto。解不出来报错交给调用方，不在这里兜底。
func frozenExecutionProfile(profile WorkflowNodeAgentProfile, nodeRun NodeRun) WorkflowNodeAgentProfile {
	if strings.TrimSpace(nodeRun.CapabilityBasis) == "" {
		resolved, err := ResolveNodeAgentProfile(profile)
		if err != nil {
			return profile
		}
		return resolved
	}
	return workflowFrozenNodeProfile(profile, nodeRun)
}
