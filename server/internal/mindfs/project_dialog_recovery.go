package mindfs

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
			if out.State != ProjectInboxConsumed {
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
			text, err := verifiedDialogReply(ctx, tx, c, msg, out.Actions)
			if err == nil && text == "" && len(out.Actions) == 0 {
				text, err = verifiedDialogRepair(ctx, tx, c, msg)
			}
			if err != nil || text == "" {
				return err
			}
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

func verifiedDialogReply(ctx context.Context, tx *sql.Tx, c ProjectContext, msg ProjectDialogMessage, actions []ProjectDialogActionFact) (string, error) {
	if len(actions) == 0 {
		return verifiedCreationReply(ctx, tx, c, msg)
	}
	request := projectDialogInboxRequestID(msg.ID)
	var runs []string
	for _, a := range actions {
		ok, err := verifiedDialogLaunch(ctx, tx, c, request, a)
		if err != nil || !ok {
			return "", err
		}
		runs = append(runs, a.RunID)
	}
	text := fmt.Sprintf("上轮回复中断。已核实以下工作流启动过，恢复时没有重复派发。\n\n%s\n\n这条回执只确认启动，任务完成和验收情况仍需核实。", strings.Join(runs, "\n"))
	return text, nil
}

var errDialogEmptyReply = errors.New("project dialog: completed without a final reply")

// Only a completed call can retire a workspace input as empty. In particular,
// keep unresolved launch receipts available for reconciliation after restart.
func (rs *RouterService) finishEmptyDialog(ctx context.Context, c ProjectContext, msg ProjectDialogMessage, started bool) (string, error) {
	inbox := rs.taskStore().ProjectInbox()
	var text string
	err := inbox.runTx(ctx, func(tx *sql.Tx) error {
		out := ProjectDialogResult{MessageID: msg.ID}
		if err := rs.service.readProjectDialogResult(ctx, tx, c, &out, true); err != nil {
			return err
		}
		if out.State != ProjectInboxConsumed {
			return ErrProjectInboxConflict
		}
		req := projectDialogInboxRequestID(msg.ID)
		reply, err := verifiedDialogReply(ctx, tx, c, msg, out.Actions)
		if err != nil {
			return err
		}
		if reply != "" {
			text = reply
			return commitDialogReplyTx(ctx, tx, inbox, msg, &text, c, nil)
		}
		if len(out.Actions) > 0 {
			return ErrProjectDialogResultEvidenceMissing
		}
		if !started || !workspaceTaskRequest(msg) || c.ContextKey != ProjectMainContextKey {
			return errors.New("project dialog: user message and nonblank answer required")
		}
		return retireDialogInputTx(ctx, tx, inbox, c, req, msg.ID, dialogEmptyReply)
	})
	if err != nil {
		return "", err
	}
	if text == "" {
		return "", errDialogEmptyReply
	}
	return text, nil
}

// A created card is a durable effect even when it has no Run. Verify every
// child before closing the input so splitOrigin can still resume its siblings.
func verifiedCreationReply(ctx context.Context, tx *sql.Tx, c ProjectContext, msg ProjectDialogMessage) (string, error) {
	if !workspaceTaskRequest(msg) || c.ContextKey != ProjectMainContextKey {
		return "", nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.name,t.create_worktree,e.payload_json
 FROM task_events e JOIN tasks t ON t.id=e.task_id
 WHERE t.root_id=? AND e.type='task_created' AND json_valid(e.payload_json)
 AND json_extract(e.payload_json,'$.project_split.message_id')=?
 ORDER BY json_extract(e.payload_json,'$.project_split.sequence')`, c.RootID, msg.ID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []string
	seen := make(map[int]bool)
	for rows.Next() {
		var id, name, raw string
		var worktree bool
		if err := rows.Scan(&id, &name, &worktree, &raw); err != nil {
			return "", err
		}
		data := parseProjectReviewOrigin(raw)
		if !data.Intake || data.Input != msg.Body || data.Split.MessageID != msg.ID || data.Split.Sequence < 0 || seen[data.Split.Sequence] {
			return "", ErrProjectDialogResultEvidenceMissing
		}
		seen[data.Split.Sequence] = true
		key := newProjectIntakeIdentity(c.RootID, data.Split, name, data.Input)
		if worktree {
			key.payload = projectIntakeDigest([]string{"worktree", key.payload})
		}
		var matches bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_task_intakes i
 JOIN project_task_routes r ON r.root_id=i.root_id AND r.task_id=i.task_id
 WHERE i.root_id=? AND i.task_id=? AND i.identity_hash=? AND i.payload_hash=?
 AND r.project_id=? AND r.node_id=? AND r.owner_id=? AND r.root_instance=? AND r.binding_revision=?
 AND r.phase='active' AND r.owner_side='project')`, c.RootID, id, key.key, key.payload, c.ProjectID, c.NodeID, c.OwnerID, c.RootInstance, c.Revision).Scan(&matches)
		if err != nil {
			return "", err
		}
		if !matches {
			return "", ErrProjectDialogResultEvidenceMissing
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return "", err
	}
	return "回复中断，已核实建卡记录。执行进度仍需核对。\n\n" + strings.Join(ids, "\n"), nil
}
