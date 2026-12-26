package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var projectNodeOperations = []string{"send", "interrupt", "resume", "reconcile"}

// The node row, attempt, session and binding are all part of the approved
// snapshot. A node name alone can silently resolve to a replacement worker.
func projectControlTarget(ctx context.Context, store *TaskStore, run *Runflow, a projectCloseoutArgs) (RunflowNode, string, error) {
	fail := func(err error) (RunflowNode, string, error) { return RunflowNode{}, "", err }
	row, err := store.RunflowNodeByID(ctx, a.NodeRunID)
	if err != nil || row.RunID != run.ID || run.TaskID != a.TaskID || run.ID != a.RunID || row.NodeID == "" || row.ID != a.NodeRunID {
		return fail(ErrProjectCutoverTargetMismatch)
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return fail(err)
	}
	if workflowLatestTopLevelRunflowNodes(rows)[row.NodeID].ID != row.ID {
		return fail(ErrRunflowNodeNotActionable)
	}
	if node, ok := run.Graph.node(row.NodeID); !ok || node.Kind != NodeKindAgent {
		return fail(ErrRunflowNodeNotActionable)
	}
	switch a.Operation {
	case "send", "interrupt":
		if row.Status != RunflowNodeRunning || strings.TrimSpace(row.SessionKey) == "" {
			return fail(ErrRunflowNodeNotActionable)
		}
	case "resume":
		if !workflowNodeRetryable(row) {
			return fail(ErrRunflowNodeNotActionable)
		}
	case "reconcile":
		if unverified, _ := row.Output["unverified"].(bool); unverified {
			return fail(errors.New("project control: unverified delivery requires independent review"))
		}
	default:
		return fail(ErrProjectActionSubmitInvalid)
	}
	blob, err := json.Marshal([]any{run.ID, run.Revision, row.ID, row.NodeID, row.Status, row.PendingReason, row.ExecutionGen, row.BindingVersion, row.SessionKey, row.WorktreeID})
	if err != nil {
		return fail(err)
	}
	return row, projectPayloadHash(string(blob)), nil
}

func (r *projectActionResume) applyProjectNodeControl(ctx context.Context, p projectCloseoutProposal, task Task, run *Runflow) error {
	a := p.Args
	row, stamp, err := projectControlTarget(ctx, r.store, run, a)
	if err != nil {
		return err
	}
	if stamp != p.Stamp {
		return ErrProjectActionSubmitConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch a.Operation {
	case "resume":
		next, err := r.svc.RetryFailedWorkflowNode(ctx, task.RootID, task.ID, row.ID, a.Instruction)
		if err != nil {
			return err
		}
		if next.ID != row.ID || next.ExecutionGen != row.ExecutionGen+1 {
			return ErrProjectActionSubmitUnknown
		}
		return nil
	case "reconcile":
		result, err := r.svc.reconcileNodeProjection(ctx, task.RootID, task.ID, row.NodeID, a.Instruction, &row)
		if err != nil {
			return err
		}
		if result.RunID != run.ID || len(result.Skipped) > 0 {
			return fmt.Errorf("project control: node reconciliation skipped")
		}
		return nil
	case "send", "interrupt":
		act, err := r.svc.ActivityServiceForRoot(task.RootID)
		if err != nil {
			return err
		}
		decision := &RouterDecision{ID: p.actionID(), RootID: task.RootID, TaskID: task.ID}
		action := RouterAction{Seq: *a.ActionSeq, RunID: run.ID, RunflowNodeID: row.ID, NodeID: row.NodeID, BoundSessionKey: row.SessionKey, Reason: a.Instruction}
		if a.Operation == "send" {
			action.Kind = RouterActionSendToNode
			action.Body = a.Instruction
			return act.applyRouteSendToNode(ctx, decision, task, action)
		}
		action.Kind = RouterActionInterruptNode
		canceller := r.svc.workflowCancellerFor(task.RootID)
		if canceller == nil {
			return errors.New("project control: no worker interrupt handler")
		}
		plan := projectInterruptPlan{Decision: decision, Task: task, Action: action, Kind: string(action.Kind), Row: row, Interrupt: true}
		outcome, err := act.executeProjectInterrupt(ctx, plan, projectInterruptCallbacks{Interrupt: func(c context.Context) error {
			_, current, err := projectControlTarget(c, r.store, run, a)
			if err != nil {
				return err
			}
			if current != stamp {
				return ErrProjectActionSubmitConflict
			}
			return canceller.CancelWorkflowNode(c, row)
		}})
		if err != nil {
			return err
		}
		if !outcome.Interrupted {
			return ErrRunflowNodeNotActionable
		}
		return act.noteInterrupt(ctx, decision, task, action, "节点 "+row.NodeID)
	default:
		return ErrProjectActionSubmitInvalid
	}
}
