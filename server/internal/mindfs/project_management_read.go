package mindfs

import (
	"context"
	"encoding/json"
	"errors"
)

// Query receipts independently of the approval status: an accepted decision
// does not imply execution, and an interrupted settlement may have an effect.
func projectManagementRead(ctx context.Context, turn *ProjectContextTurn, s *TaskStore, id, view string, offset int, out map[string]any) (string, error) {
	svc := turn.holder.service
	main := projectDialogMainBinding(turn)
	switch view {
	case "resources":
		resources, err := projectResourceSummary(ctx, svc, s, turn, id, offset)
		if err != nil {
			return "", err
		}
		out["resources"] = resources
	case "integration":
		if id == "" || offset != 0 || !svc.taskPilotStatus(ctx, main, id).Eligible {
			return "", ErrProjectDialogActionNotPiloted
		}
		t, err := readAcceptanceTask(ctx, s, id)
		if err != nil {
			return "", err
		}
		run, err := projectBoundRun(ctx, s, id)
		if err != nil || run == nil {
			return "", ErrProjectCutoverTargetMismatch
		}
		r, err := projectIntegrationStatus(ctx, svc, s, t, run)
		if err != nil {
			return "", err
		}
		out["integration"] = r
	case "plan_history":
		if err := s.ensureProjectPlanSchema(ctx); err != nil {
			return "", err
		}
		if id != "" {
			return "", ErrProjectActionSubmitInvalid
		}
		rows, err := s.db.QueryContext(ctx, `SELECT version,goal,stage,roadmap FROM project_workspace_plans WHERE project_id=? AND root_instance=? AND revision=? ORDER BY version DESC LIMIT 11 OFFSET ?`, main.ProjectID, main.RootInstance, main.Revision, offset)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		plans := make([]map[string]any, 0, 10)
		for rows.Next() {
			if len(plans) == 10 {
				out["next_offset"] = offset + 10
				break
			}
			var ver int64
			var goal, stage, roadmap string
			if err = rows.Scan(&ver, &goal, &stage, &roadmap); err != nil {
				return "", err
			}
			goal, _ = redactRouterReadContent(goal)
			stage, _ = redactRouterReadContent(stage)
			roadmap, _ = redactRouterReadContent(roadmap)
			plans = append(plans, map[string]any{"version": ver, "goal": goal, "stage": stage, "roadmap": roadmap})
		}
		if err = rows.Err(); err != nil {
			return "", err
		}
		out["items"] = plans
	case "operations":
		if id == "" {
			return "", ErrProjectActionSubmitInvalid
		}
		if err := projectOperations(ctx, s, id, svc.ApprovalUser(), offset, out); err != nil {
			return "", err
		}
	}
	return marshalRouterToolJSON(out)
}

func projectOperations(ctx context.Context, s *TaskStore, id, user string, offset int, out map[string]any) error {
	if user == "" {
		return errors.New("APPROVAL_ACCOUNT_UNAVAILABLE")
	}
	// New projects have no snapshot or claim tables until their first action.
	for _, table := range []string{"pending_asks", "project_action_snapshots", "project_task_cutover_claims"} {
		exists, err := projectExecTablePresent(ctx, s.db, table)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if table != "pending_asks" {
			var has bool
			err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pending_asks WHERE root_id=? AND user_id=? AND task_id=? AND kind='approval' AND action_kind LIKE 'project.%')", s.root.ID, user, id).Scan(&has)
			if err != nil {
				return err
			}
			if has && table == "project_task_cutover_claims" {
				if err = ensureProjectCutoverSchema(ctx, s.db); err != nil {
					return err
				}
				continue
			}
			if has {
				return errors.New("PROJECT_ACTION_SNAPSHOTS_UNAVAILABLE")
			}
		}
		out["items"] = []map[string]any{}
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.action_kind,a.status,a.created_at,a.decided_by,
 COALESCE(json_extract(a.action_payload_json,'$.action_id'),''),COALESCE(nullif(a.runflow_id,''),nullif(c.run_id,''),json_extract(effect.payload_json,'$.run_id'),json_extract(snap.payload_json,'$.Args.run_id'),json_extract(a.execution_result_json,'$.run_id'),''),COALESCE(c.state,''),COALESCE(json_extract(snap.payload_json,'$.Args.management.op'),json_extract(snap.payload_json,'$.Args.disposition.kind'),''),a.execution_error,a.execution_unknown_reason,
 COALESCE(effect.payload_json,''),COALESCE(receipt.payload_json,'')
 FROM pending_asks a
 LEFT JOIN project_action_snapshots snap ON snap.request_id=a.decision_id
 LEFT JOIN project_task_cutover_claims c ON c.root_id=a.root_id AND c.task_id=a.task_id AND c.effect_id=json_extract(a.action_payload_json,'$.action_id')
 LEFT JOIN task_events effect ON effect.id='project-effect:'||json_extract(a.action_payload_json,'$.action_id') AND effect.task_id=a.task_id AND effect.type='project_effect'
 LEFT JOIN task_events receipt ON receipt.id='management:'||json_extract(a.action_payload_json,'$.action_id') AND receipt.task_id=a.task_id AND receipt.type='project_management'
 WHERE a.root_id=? AND a.user_id=? AND a.task_id=? AND a.kind='approval' AND a.action_kind LIKE 'project.%'
 ORDER BY a.created_at DESC,a.id DESC LIMIT 11 OFFSET ?`, s.root.ID, user, id, offset)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := make([]map[string]any, 0, 10)
	for rows.Next() {
		if len(items) == 10 {
			out["next_offset"] = offset + 10
			break
		}
		var ask, kind, status, created, actor, action, run, claim, op, failure, unknown, effect, receipt string
		if err = rows.Scan(&ask, &kind, &status, &created, &actor, &action, &run, &claim, &op, &failure, &unknown, &effect, &receipt); err != nil {
			return err
		}
		row := map[string]any{"approval_id": ask, "action_id": action, "action_kind": kind, "run_id": run, "status": status, "created_at": created, "decided_by": actor, "effect_recorded": effect != ""}
		row["claim_state"] = claim
		if op != "" {
			row["op"] = op
		}
		if failure != "" || unknown != "" {
			msg, _ := redactRouterReadContent(failure + " " + unknown)
			row["reason"], _ = truncateRouterReadContent(msg, 1024)
		}
		if receipt != "" {
			var report map[string]any
			if err = json.Unmarshal([]byte(receipt), &report); err != nil {
				return err
			}
			row["receipt"] = report
		}
		if status == "execution_unknown" {
			row["next_step"] = "reconcile the original action; do not resubmit"
		}
		items = append(items, row)
	}
	out["items"] = items
	return rows.Err()
}
