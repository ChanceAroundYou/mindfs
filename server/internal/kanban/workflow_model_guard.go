package kanban

import (
	"encoding/json"
	"fmt"
	"strings"

	"mindfs/internal/dispatch"
)

// validateWorkflowNodeModel enforces the dispatch explicit-model contract on the
// profile a node will actually execute with (graph params plus any frozen
// connector). It rejects the two configurations that would otherwise fall
// through to a harness default:
//
//   - an empty model that no capability fallback deliberately dropped, and
//   - a model that is absent from the allowlist of a declared connector.
//
// Two configurations are allowed on purpose. A capability fallback that dropped
// an authored model is recorded in the frozen CapabilityBasis and is an audited
// engine decision, not an omitted model. A non-empty model with no declared
// connector keeps the inheritance path working: the model is explicit, so
// nothing defaults silently, and there is no harness against which to look up an
// allowlist.
func validateWorkflowNodeModel(profile WorkflowNodeAgentProfile, basis, nodeID string) error {
	model := strings.TrimSpace(profile.Model)
	if model == "" {
		if workflowModelDroppedByFallback(basis) {
			return nil
		}
		return fmt.Errorf("workflow node %q has no explicit model; harness defaults are not allowed", nodeID)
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

func workflowModelDroppedByFallback(basis string) bool {
	basis = strings.TrimSpace(basis)
	if basis == "" {
		return false
	}
	var frozen workflowConnectorCapabilityBasis
	if err := json.Unmarshal([]byte(basis), &frozen); err != nil {
		return false
	}
	return frozen.Fallback && frozen.DroppedKnobs
}