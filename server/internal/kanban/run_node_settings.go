package kanban

import (
	"context"
	"errors"
	"strings"
)

type RunNodeSettings struct {
	RunID    string  `json:"run_id"`
	Revision int     `json:"revision"`
	Prompt   *string `json:"prompt"`
	Agent    string  `json:"agent"`
	Model    string  `json:"model"`
}

// UpdateRunNodeSettings changes future execution defaults only. Never reset a
// completed row, enqueue a retry or change the MindFS session binding.
func (s *Service) UpdateRunNodeSettings(ctx context.Context, root, taskID, nodeID string, p RunNodeSettings) error {
	store, task, err := s.loadForMove(ctx, root, taskID)
	if err != nil {
		return err
	}
	run, found, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return err
	}
	if !found || run == nil || run.ID != p.RunID || run.Revision != p.Revision {
		return ErrRunConflict
	}
	if _, err = requireAgentNode(run, nodeID); err != nil {
		return err
	}
	if p.Prompt != nil {
		if workflowParamsContainParameterPlaceholder(map[string]any{"prompt": *p.Prompt}) {
			return errors.New(runflowBoundSnapshotMessage)
		}
		setGraphNodeParam(&run.Graph, nodeID, "prompt", *p.Prompt)
	} else {
		if strings.TrimSpace(p.Agent) == "" || strings.TrimSpace(p.Model) == "" || len(p.Agent) > 64 || len(p.Model) > 128 {
			return errors.New("invalid agent/model")
		}
		setGraphNodeParam(&run.Graph, nodeID, "agent", p.Agent)
		setGraphNodeParam(&run.Graph, nodeID, "model", p.Model)
		node, _ := requireAgentNode(run, nodeID)
		if err := validateWorkflowNodeModel(run.Graph.AgentProfileFor(node), "", nodeID); err != nil {
			return err
		}
	}
	if err := ValidateWorkflowDefinition(run.Graph); err != nil {
		return err
	}
	return store.SaveRunflow(ctx, run)
}
