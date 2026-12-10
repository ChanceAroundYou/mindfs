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
	harness := strings.TrimSpace(profile.Harness)
	if harness == "" {
		harness = strings.TrimSpace(profile.Agent)
	}
	if harness == "" {
		return nil
	}
	if _, err := dispatch.ValidateModel(harness, model); err != nil {
		return fmt.Errorf("workflow node %q model %q rejected: %w", nodeID, model, err)
	}
	return nil
}