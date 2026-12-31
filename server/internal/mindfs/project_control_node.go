package mindfs

import (
	"context"
	"database/sql"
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
	stamp, err := projectControlTargetStamp(run, row)
	if err != nil {
		return fail(err)
	}
	return row, stamp, nil
}

func projectControlTargetStamp(run *Runflow, row RunflowNode) (string, error) {
	blob, err := json.Marshal([]any{run.ID, run.Revision, row.ID, row.NodeID, row.Status, row.PendingReason, row.ExecutionGen, row.BindingVersion, row.SessionKey, row.WorktreeID})
	if err != nil {
		return "", err
	}
	return projectPayloadHash(string(blob)), nil
}

func (r *projectActionResume) applyProjectNodeControl(ctx context.Context, p projectCloseoutProposal, task Task, run *Runflow) error {
	a := p.Args
	if a.Operation == "resume" || a.Operation == "send" {
		ctx = context.WithValue(ctx, projectCorrectionFactKey{}, true)
		ctx = context.WithValue(ctx, projectCorrectionOperationKey{}, a.Operation)
		ctx = context.WithValue(ctx, projectCorrectionActionKey{}, p.actionID())
		if a.RepairSource != nil {
			ctx = context.WithValue(ctx, projectRepairSourceKey{}, *a.RepairSource)
		}
	}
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
		next, err := r.svc.retrySupervisedNode(ctx, task.RootID, task.ID, row.ID, "project_resume", "", "",
			&projectNodeCorrection{target: row, instruction: a.Instruction})
		if err != nil {
			return err
		}
		if next.ID != row.ID || next.ExecutionGen != row.ExecutionGen+1 {
			return ErrProjectActionSubmitUnknown
		}
		return nil
	case "reconcile":
		result, err := r.svc.reconcileNodeProjection(ctx, task.RootID, task.ID, row.NodeID, a.Instruction, &row, run)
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
			return act.applyBoundSendToNode(ctx, decision, task, action, &row)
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

// Only an approved project resume carries a new instruction. Generic retry
// reasons are audit metadata and never enter a Worker prompt.
type projectNodeCorrection struct {
	target      RunflowNode
	instruction string
}

func (c *projectNodeCorrection) bind(row *RunflowNode) error {
	expected := c.target
	if row.Status != expected.Status || row.PendingReason != expected.PendingReason || !sameExecutionBinding(expected, *row) {
		return ErrProjectActionSubmitConflict
	}
	row.Input["project_correction"] = c.instruction
	row.Input["project_correction_gen"] = fmt.Sprint(row.ExecutionGen + 1)
	return nil
}

func withProjectCorrection(row RunflowNode, prompt string) string {
	instruction, _ := row.Input["project_correction"].(string)
	if instruction == "" || row.Input["project_correction_gen"] != fmt.Sprint(row.ExecutionGen) {
		return prompt
	}
	return appendProjectCorrectionPrompt(prompt, instruction)
}

func appendProjectCorrectionPrompt(prompt, instruction string) string {
	return prompt + "\n\n## 项目负责人本代执行指令\n" + strings.TrimSpace(instruction) +
		"\n\n按原任务目标与范围执行，并保留用户明确限制以及生产和费用边界。旧节点方案和历史进度仅作背景；可在原范围内调整执行顺序，并对每项结果分别验证。历史记录、旧方案和既往尝试都不构成新的授权。"
}

// withProjectCorrectionForExecution also reads the legacy project-repair
// marker. Old rows had no generation field, so a matching durable retry event
// is required before the marker can be interpreted as this generation's order.
func withProjectCorrectionForExecution(ctx context.Context, store *TaskStore, row RunflowNode, prompt string) (string, error) {
	if corrected := withProjectCorrection(row, prompt); corrected != prompt {
		return corrected, nil
	}
	if store == nil || row.Input["user_answer_activity_id"] != routerNodeAnswerPrefix+"project-repair" {
		return prompt, nil
	}
	instruction, _ := row.Input["user_answer"].(string)
	if strings.TrimSpace(instruction) == "" {
		return prompt, nil
	}
	var sameGeneration bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM runflow_events e
 WHERE e.run_id=? AND e.node_id=? AND e.node_run_id=? AND e.type=?
 AND json_extract(e.payload_json,'$.reason')='project_repair'
 AND CAST(json_extract(e.payload_json,'$.execution_gen') AS INTEGER)=?)`,
		row.RunID, row.NodeID, row.ID, WorkflowEventNodeRetried, row.ExecutionGen).Scan(&sameGeneration)
	if err != nil {
		return prompt, err
	}
	if !sameGeneration {
		return prompt, nil
	}
	return appendProjectCorrectionPrompt(prompt, instruction), nil
}

func sameRunningExecution(expected, current RunflowNode) bool {
	return current.Status == RunflowNodeRunning && sameExecutionBinding(expected, current)
}

func sameExecutionBinding(expected, current RunflowNode) bool {
	return expected.RunID == current.RunID &&
		expected.ID == current.ID && expected.NodeID == current.NodeID && expected.ExecutionGen == current.ExecutionGen &&
		expected.BindingVersion == current.BindingVersion && expected.SessionKey == current.SessionKey
}

// A restart can keep both the session and binding version. Use the durable
// send action to recover the approved generation, never the current one.
func (s *TaskStore) projectSendCurrent(ctx context.Context, taskID string, row RunflowNode, commentID string) (bool, error) {
	if !isProjectCorrection(commentID) {
		return true, nil
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM project_interrupt_actions a
 JOIN runflow_nodes n ON n.id=a.runflow_node_id AND n.execution_gen=a.execution_gen
 AND n.binding_version=a.binding_version AND n.session_key=a.session_key
 JOIN task_execution_engines e ON e.task_id=a.task_id AND e.runflow_id=n.run_id AND e.engine=?
 JOIN runflows r ON r.id=n.run_id AND r.task_id=a.task_id
 JOIN tasks t ON t.id=a.task_id AND t.root_id=a.root_id AND t.archived_at=''
 WHERE a.root_id=? AND a.task_id=? AND a.action_kind=? AND 'route-send:'||a.decision_id||':'||a.action_seq=?
 AND n.status=? AND n.node_id=a.node_id AND n.run_id=? AND n.id=? AND n.execution_gen=? AND n.binding_version=? AND n.session_key=?)`,
		EngineWorkflow, s.root.ID, taskID, RouterActionSendToNode, commentID, RunflowNodeSuccess, row.RunID, row.ID, row.ExecutionGen, row.BindingVersion, row.SessionKey).Scan(&ok)
	return ok, err
}

const (
	correctionQueued    = "node_correction_queued"
	correctionDelivered = "node_correction_delivered"
)

func isProjectCorrection(commentID string) bool {
	return strings.HasPrefix(commentID, "route-send:pact-")
}

// Keep receipts atomic with the queue transition. Neither event asserts
// execution of the instruction, which requires independent output evidence.
func projectCorrectionReceipt(ctx context.Context, tx *sql.Tx, row RunflowNode, id, kind string) error {
	_, err := appendRunflowEventTx(ctx, tx, RunflowEvent{
		RunID: row.RunID, NodeID: row.NodeID, RunflowNodeID: row.ID, Type: kind,
		Payload: map[string]any{"delivery_id": id, "execution_gen": row.ExecutionGen},
	})
	return err
}

func (s *TaskStore) confirmProjectCorrection(ctx context.Context, exec WorkflowNodeExecution, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	consumed, err := s.MessageQueueTx(tx).ConfirmConsumed(ctx, id, workflowCommentTarget(exec))
	if err != nil {
		return err
	}
	if !consumed {
		return ErrCommentBindingConflict
	}
	if err := projectCorrectionReceipt(ctx, tx, exec.RunflowNode, id, correctionDelivered); err != nil {
		return err
	}
	return tx.Commit()
}
