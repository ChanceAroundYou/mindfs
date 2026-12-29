package kanban

import (
	"context"
	"fmt"
	"strings"
)

// Resolve selectors before deriving the action identity, so aliases name the
// same task. Only explicitly supplied business fields enter the automatic seq.
func prepareCloseoutSelector(ctx context.Context, store *TaskStore, turn *ProjectContextTurn, kind string, a *projectCloseoutArgs) error {
	selector := strings.TrimSpace(a.Task)
	if selector == "" {
		selector = strings.TrimSpace(a.TaskID)
	}
	if selector == "" || kind == "control_run" && a.RunID == "" {
		return ErrProjectActionSubmitInvalid
	}
	id, err := resolveProjectSelector(ctx, store, turn, selector)
	if err != nil {
		return err
	}
	if strings.TrimSpace(a.Task) != "" && strings.TrimSpace(a.TaskID) != "" {
		return ErrProjectActionSubmitInvalid
	}
	a.TaskID, a.Task = id, ""
	if a.ActionSeq == nil {
		seq := projectAutoSeq(struct {
			Kind string              `json:"kind"`
			Args projectCloseoutArgs `json:"args"`
		}{kind, *a})
		a.ActionSeq = &seq
	}
	return nil
}

func applyCloseoutDefaults(ctx context.Context, svc *Service, store *TaskStore, kind string, a *projectCloseoutArgs) error {
	run, err := projectBoundRun(ctx, store, a.TaskID)
	if err != nil {
		return err
	}
	if a.RunID == "" {
		if turn, ok := ProjectContextTurnFromContext(ctx); !ok || !turn.matchesObservedRun(a.TaskID, run) {
			return ErrProjectCutoverTargetMismatch
		}
		a.RunID = runIDOf(run)
	}
	if kind != "request_repair" {
		return nil
	}
	if run == nil || run.ID != a.RunID {
		return ErrProjectActionSubmitInvalid
	}
	if a.NodeRunID == "" {
		rows, err := store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return err
		}
		var ids []string
		for nodeID, row := range workflowLatestTopLevelRunflowNodes(rows) {
			node, ok := workflowNodeByID(run.Graph, nodeID)
			if ok && node.Kind == NodeKindAgent {
				ids = append(ids, row.ID)
			}
		}
		if len(ids) != 1 {
			return fmt.Errorf("project closeout: specify node_run_id; found %d top-level agent nodes", len(ids))
		}
		a.NodeRunID = ids[0]
	}
	if a.RepairSource == nil {
		task, err := readAcceptanceTask(ctx, store, a.TaskID)
		if err != nil {
			return err
		}
		a.RepairSource, err = projectReadRepairSource(ctx, svc, store, task, run)
		if err != nil {
			return err
		}
	}
	return nil
}

// On replay, omitted values belong to the frozen request, not today's Run.
func restoreCloseoutDefaults(p *projectCloseoutProposal, saved projectCloseoutProposal) error {
	if p.Args.RunID == "" {
		p.Args.RunID = saved.Args.RunID
	}
	if p.Kind == "request_repair" {
		if p.Args.NodeRunID == "" {
			p.Args.NodeRunID = saved.Args.NodeRunID
		}
		if p.Args.RepairSource == nil {
			p.Args.RepairSource = saved.Args.RepairSource
		}
	}
	return normalizeProjectCloseout(p.Kind, &p.Args)
}
