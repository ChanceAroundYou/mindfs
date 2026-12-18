package kanban

import (
	"fmt"
	"strings"
)

// validateRouterNodeModelChange checks the model against the executor that will
// run the node. A model accepted by one harness must not be written onto a node
// bound to another harness only to fail after the next attempt starts.
func validateRouterNodeModelChange(brief *SituationBrief, nodeID, model string) error {
	model = strings.TrimSpace(model)
	if brief == nil || brief.LatestRun == nil {
		return nil
	}
	var node *WorkflowNode
	for i := range brief.LatestRun.Graph.Nodes {
		if brief.LatestRun.Graph.Nodes[i].ID == nodeID {
			node = &brief.LatestRun.Graph.Nodes[i]
			break
		}
	}
	if node == nil {
		return fmt.Errorf("set_node_model: unknown node %q", nodeID)
	}
	profile := brief.LatestRun.Graph.AgentProfileFor(*node)
	if err := validateWorkflowNodeModel(profile, "", nodeID); err != nil {
		return fmt.Errorf("set_node_model: %w", err)
	}
	if model != "" && !isWorkflowHarnessDefault(model) {
		profile.Model = model
		if err := validateWorkflowNodeModel(profile, "", nodeID); err != nil {
			return fmt.Errorf("set_node_model: %w", err)
		}
	}
	return nil
}
