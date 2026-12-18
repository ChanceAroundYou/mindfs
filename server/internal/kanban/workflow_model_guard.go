package kanban

import (
	"fmt"
	"strings"

	"mindfs/internal/dispatch"
)

// validateWorkflowNodeModel enforces the dispatch explicit-model contract on the
// profile a node will actually execute with (graph params plus any frozen
// connector).
//
// Harness default is a first-class choice now: an empty model (neither the node
// nor workflow defaults picked one) and the explicit "default" sentinel both
// mean "let the harness choose". They skip the allowlist because there is no
// concrete model to look up. Every concrete model still fails closed against the
// declared connector's allowlist.
//
// The basis argument is retained for callers that already freeze the connector
// capability audit; the choice to default no longer depends on it.
func validateWorkflowNodeModel(profile WorkflowNodeAgentProfile, basis, nodeID string) error {
	model := strings.TrimSpace(profile.Model)
	if model == "" || isWorkflowHarnessDefault(model) {
		return nil
	}
	agent := strings.TrimSpace(profile.Harness)
	if agent == "" {
		agent = strings.TrimSpace(profile.Agent)
	}
	if strings.EqualFold(agent, NodeAgentAuto) {
		// auto 的模型清单就是它要解到的那个 agent 的清单：解不到就报错，
		// 不因为「没有名单」放行一个可能起错 agent 的模型。
		resolved, ok := dispatch.ResolveAgent(model)
		if !ok {
			return fmt.Errorf("workflow node %q agent %q cannot serve model %q", nodeID, NodeAgentAuto, model)
		}
		agent = resolved
	}
	if agent == "" {
		return nil
	}
	if _, err := dispatch.ValidateModel(agent, model); err != nil {
		return fmt.Errorf("workflow node %q model %q rejected: %w", nodeID, model, err)
	}
	return nil
}