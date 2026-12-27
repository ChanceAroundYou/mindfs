package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// The owner is recorded atomically with inbox consumption but before calling the model.
// Unknown owner provenance never authorizes replay or a fabricated response.
func trackDialogProcess(ctx context.Context, tx *sql.Tx, c ProjectContext, request string) error {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO project_dialog_process(request_id,host,pid,node_id,root_instance,revision)
 SELECT request_id,?,?,?,?,? FROM project_inbox_messages
 WHERE request_id=? AND state='consumed' AND turn_id=request_id`, host, os.Getpid(), c.NodeID, c.RootInstance, c.Revision, request)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrProjectInboxConflict
	}
	return nil
}

// A finished, failed model invocation or a known exited original owner is
// required. An idle lane or an old timestamp alone is insufficient.
func (s *Service) recoverDialogReplies(ctx context.Context, store *TaskStore, c ProjectContext) error {
	if c.ContextKey != ProjectMainContextKey || c.TaskID != "" || c.RootID != store.root.ID {
		return nil
	}
	if err := projectUsageSchema(ctx, store); err != nil {
		return err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT m.id FROM project_inbox_messages i
 JOIN project_dialog_messages m ON m.id=substr(i.request_id,length('dialog:')+1)
 WHERE i.root_id=? AND i.project_id=? AND i.session_key=? AND i.binding_version=?
 AND i.task_id='' AND i.state='consumed' AND i.request_id=i.turn_id AND i.request_id='dialog:'||m.id
 AND m.root_id=i.root_id AND m.project_id=i.project_id AND m.owner_id=? AND m.context_key=?
 AND m.origin=? AND m.body=i.body ORDER BY m.seq`, c.RootID, c.ProjectID, c.SessionKey, c.Revision, c.OwnerID, c.ContextKey, ProjectDialogOriginUser)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		inbox := store.ProjectInbox()
		err := inbox.runTx(ctx, func(tx *sql.Tx) error {
			var out ProjectDialogResult
			out.MessageID = id
			if err := s.readProjectDialogResult(ctx, tx, c, &out, true); err != nil {
				return err
			}
			if out.State != ProjectInboxConsumed || len(out.Actions) == 0 {
				return nil
			}
			msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx, projectDialogSelect+" WHERE id=?", id))
			if err != nil {
				return err
			}
			request := projectDialogInboxRequestID(id)
			var raw string
			err = tx.QueryRowContext(ctx, `SELECT usage_json FROM project_turn_usage
 WHERE root_id=? AND project_id=? AND root_instance=? AND revision=? AND owner_id=? AND context_key=?
 AND CASE WHEN json_valid(usage_json) THEN json_extract(usage_json,'$.turn_id')=? ELSE 0 END
 ORDER BY seq DESC LIMIT 1`, c.RootID, c.ProjectID, c.RootInstance, c.Revision, c.OwnerID, c.ContextKey, request).Scan(&raw)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				var host string
				var pid int
				err = tx.QueryRowContext(ctx, `SELECT host,pid FROM project_dialog_process WHERE request_id=? AND node_id=? AND root_instance=? AND revision=?`, request, c.NodeID, c.RootInstance, c.Revision).Scan(&host, &pid)
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				current, err := os.Hostname()
				if err != nil || current == "" || host != current || !dialogProcessExited(pid) {
					return nil
				}
			case err != nil:
				return err
			default:
				var usage projectTurnUsage
				if json.Unmarshal([]byte(raw), &usage) != nil || usage.Turn != request || usage.Finished.IsZero() || usage.Status != RouterSessionFailed {
					return nil
				}
			}
			var runs []string
			for _, a := range out.Actions {
				ok, err := verifiedDialogLaunch(ctx, tx, c, request, a)
				if err != nil || !ok {
					return err
				}
				runs = append(runs, a.RunID)
			}
			text := fmt.Sprintf("上轮回复中断。已核实以下工作流启动过，恢复时没有重复派发。\n\n%s\n\n这条回执只确认启动，任务完成和验收情况仍需核实。", strings.Join(runs, "\n"))
			return commitDialogReplyTx(ctx, tx, inbox, msg, &text, c, nil)
		})
		if err != nil && !errors.Is(err, ErrProjectInboxRevoked) && !errors.Is(err, ErrProjectDialogResultTargetMismatch) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Check the authorized action, exact task and current owner generation against
// both execution ledgers. A launch flag alone is not a Run receipt.
func verifiedDialogLaunch(ctx context.Context, tx *sql.Tx, c ProjectContext, request string, a ProjectDialogActionFact) (bool, error) {
	if !a.Started || a.RunID == "" || a.RunID != routeLaunchRunID(a.ActionID, 0) {
		return false, nil
	}
	var task, hash, raw string
	err := tx.QueryRowContext(ctx, `SELECT f.task_id,f.graph_hash,f.graph_json FROM runflows f
 JOIN project_responsibility_records r ON r.task_id=f.task_id AND r.action_id=?
 WHERE f.id=? AND f.graph_hash=json_extract(r.payload_json,'$.graph_digest') AND f.graph_hash<>'' AND NOT EXISTS (
 SELECT 1 FROM project_stops WHERE project_id=? AND node_id=? AND root_id=? AND action_id=r.action_id AND state='confirmed')`, a.ActionID, a.RunID, c.ProjectID, c.NodeID, c.RootID).Scan(&task, &hash, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rec, found, err := loadCutoverRecordTx(ctx, tx, c.RootID, task)
	if !found || err != nil {
		return false, err
	}
	if rec.binding.Ref != c.Ref || rec.binding.OwnerID != c.OwnerID || rec.binding.TaskID != task || rec.owner != ProjectCutoverSideProject || rec.phase != ProjectCutoverPhaseActive {
		return false, nil
	}
	if _, err = verifyCutoverTaskBindingTx(ctx, tx, c.RootID, task, rec.binding); err != nil {
		return false, err
	}
	decision := fmt.Sprintf("%s:action:%d", request, a.ActionNo)
	effect := deriveCutoverEffectID(rec.binding, decision, a.ActionNo)
	claim, found, err := loadCutoverClaimTx(ctx, tx, c.RootID, task, effect)
	if !found || err != nil {
		return false, err
	}
	if !sameCutoverClaimIdentity(claim, ProjectCutoverSideProject, rec.generation, projectCutoverBindingDigest(rec.binding)) || claim.BindingRevision != c.Revision || claim.State != ProjectCutoverClaimResolved || claim.RunID != a.RunID {
		return false, nil
	}
	var graph WorkflowDefinition
	var ev projectCutoverExecutionEvidence
	if json.Unmarshal([]byte(raw), &graph) != nil || WorkflowGraphHash(graph) != hash || json.Unmarshal([]byte(claim.EvidenceJSON), &ev) != nil {
		return false, nil
	}
	want := projectCutoverExecutionEvidence{
		Version: cutoverExecutionEvidenceVersion, EffectID: effect,
		Side: string(ProjectCutoverSideProject), Entrypoint: cutoverExecutionEntryProject,
		DecisionID: decision, ActionSeq: a.ActionNo, Kind: string(RouterActionRunWorkflow),
		ActionID: a.ActionID, TaskID: task, RunID: a.RunID, GraphDigest: hash,
	}
	return ev == want, nil
}
