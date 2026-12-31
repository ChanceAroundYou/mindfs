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

// Every management proposal is task-scoped and uses the same frozen approval,
// claim and effect record as the other project actions.
type projectManagement struct {
	RequestID  string                 `json:"request_id,omitempty"`
	Actions    []projectReconcileItem `json:"actions,omitempty"`
	Writes     []projectBatchWrite    `json:"writes,omitempty"`
	Op         string                 `json:"op"`
	ApprovalID string                 `json:"approval_id,omitempty"`
	Baseline   string                 `json:"baseline,omitempty"`
	Check      string                 `json:"check,omitempty"`
	Edit       *projectTaskEdit       `json:"edit,omitempty"`
	EventID    string                 `json:"event_id,omitempty"`
	At         string                 `json:"at,omitempty"`
	Version    *int64                 `json:"version,omitempty"`
	Entry      string                 `json:"entry,omitempty"`
}

func projectManagementSchema() map[string]any {
	return objectSchema(map[string]any{
		"writes":      map[string]any{"type": "array", "minItems": 1, "maxItems": 10, "items": objectSchema(map[string]any{"request_id": map[string]any{"type": "string"}, "task": map[string]any{"type": "string"}, "op": map[string]any{"type": "string", "enum": []string{"complete_task", "archive_task"}}, "run_id": map[string]any{"type": "string"}, "summary": map[string]any{"type": "string"}}, []string{"request_id", "task", "op"})},
		"request_id":  map[string]any{"type": "string", "description": "worker_resource 原始请求号"},
		"actions":     map[string]any{"type": "array", "minItems": 1, "maxItems": 10, "items": objectSchema(map[string]any{"task": map[string]any{"type": "string"}, "approval_id": map[string]any{"type": "string"}}, []string{"task", "approval_id"})},
		"approval_id": map[string]any{"type": "string", "description": "仅 reconcile_action，原审批记录的 approval_id"},
		"op":          map[string]any{"type": "string", "enum": []string{"reconcile_action", "reconcile_actions", "batch_write", "allow_resource", "deny_resource", "revoke_resource", "verify", "merge", "reclaim", "update", "cancel_check", "reschedule", "decision", "risk", "milestone"}},
		"baseline":    map[string]any{"type": "string", "description": "仅 verify。task（默认）、main、本机 MindFS 干净构建对应源码 deployed、或项目内完整提交 ID。隔离快照检查不代表线上实测。"},
		"check":       map[string]any{"type": "string", "enum": []string{"git-diff-check", "go-test", "browser", "main-git-diff-check", "main-go-test"}},
		"edit":        projectTaskEditSchema(), "version": map[string]any{"type": "integer", "minimum": 0},
		"entry":    map[string]any{"type": "string", "maxLength": 1024},
		"event_id": map[string]any{"type": "string"}, "at": map[string]any{"type": "string", "description": "RFC3339"},
	}, []string{"op"})
}
func (m projectManagement) validate() error {
	if m.RequestID != "" || m.Actions != nil || m.Writes != nil || m.Op != "verify" && m.Baseline != "" || m.ApprovalID != "" || (m.Op == "update") != (m.Edit != nil) || (m.Op == "verify") != (m.Check != "") || (m.Op == "reschedule" || m.Op == "cancel_check") != (m.EventID != "") || (m.Op == "reschedule") != (m.At != "") {
		return ErrProjectActionSubmitInvalid
	}
	plan := m.Op == "risk" || m.Op == "decision" || m.Op == "milestone"
	if plan != (m.Version != nil) || plan != (m.Entry != "") {
		return ErrProjectActionSubmitInvalid
	}
	switch m.Op {
	case "risk", "decision", "milestone":
		if _, sensitive := redactRouterReadContent(m.Entry); sensitive {
			return ErrRouterReadSensitive
		}
		if *m.Version < 0 || strings.TrimSpace(m.Entry) == "" || len([]rune(m.Entry)) > 1024 {
			return ErrProjectActionSubmitInvalid
		}
	case "update":
		return validateProjectTaskEdit(*m.Edit)
	case "cancel_check", "reschedule":
		if !projectHintID(m.EventID) {
			return ErrProjectActionSubmitInvalid
		}
		if m.Op == "reschedule" {
			if _, err := time.Parse(time.RFC3339, m.At); err != nil {
				return err
			}
		}
	case "verify":
		if _, err := m.verifyBaseline(); err != nil {
			return err
		}
		switch m.Check {
		case "git-diff-check", "go-test", "browser", "main-git-diff-check", "main-go-test":
		default:
			return ErrProjectActionSubmitInvalid
		}
	case "merge", "reclaim":
	default:
		return ErrProjectActionSubmitInvalid
	}
	return nil
}
func managementStamp(ctx context.Context, svc *Service, s *TaskStore, t Task, run *Runflow, m projectManagement) (string, error) {
	if err := m.validate(); err != nil {
		return "", err
	}
	switch m.Op {
	case "update":
		if run != nil || t.Status != StatusPending || t.StartedAt != "" {
			return "", errors.New("only an unstarted task can be edited")
		}
		if m.Edit.DependsOn != nil {
			if _, err := s.db.ExecContext(ctx, projectTaskEditDDL); err != nil {
				return "", err
			}
			tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				return "", err
			}
			defer tx.Rollback()
			if err = validateProjectTaskEditDependencies(ctx, tx, t.RootID, t.ID, *m.Edit.DependsOn); err != nil {
				return "", err
			}
			tx.Rollback()
		}
		return projectTaskEditStamp(ctx, s, t, run, *m.Edit)
	case "verify":
		return projectVerifyStamp(ctx, s, t, run, m.Check, m.Baseline)
	case "merge", "reclaim":
		return projectIntegrationStamp(ctx, svc, s, t, run, m.Op)
	case "risk", "decision", "milestone":
		return fmt.Sprintf("plan-v%d", *m.Version), nil
	case "cancel_check", "reschedule":
		if run == nil {
			return "", ErrProjectCutoverTargetMismatch
		}
		if m.Op == "reschedule" {
			at, _ := time.Parse(time.RFC3339, m.At)
			if at.Unix() <= time.Now().Unix() {
				return "", errors.New("scheduled check must be in the future")
			}
		}
		var body string
		err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM router_events WHERE id=? AND root_id=? AND task_id=? AND run_id=? AND status='pending' AND kind='scheduled_check' AND instance_key LIKE 'project-check:%'`, m.EventID, t.RootID, t.ID, run.ID).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("check no longer pending on this run")
		}
		return projectPayloadHash(body), err
	}
	return "", ErrProjectActionSubmitInvalid
}

func (r *projectActionResume) applyManagement(ctx context.Context, p projectCloseoutProposal, t Task, run *Runflow) error {
	m := p.Args.Management
	start := time.Now().UTC()
	var result map[string]any
	var base ProjectPlan
	var err error
	switch m.Op {
	case "update":
		_, err = applyProjectTaskEdit(ctx, r.store, t, run, *m.Edit, p.Stamp)
		return err
	case "verify":
		result, err = runProjectVerification(ctx, r.store, t, run, m.Check, m.Baseline, p.Stamp)
		// A failed isolated process is a settled attempt, not an unknown write.
		if err != nil {
			safe, _ := projectVerifyRedactOutput(err.Error(), r.store.root.RootPath, t.WorktreePath)
			result = map[string]any{"state": "error", "error": safe, "check": m.Check, "baseline": m.Baseline, "stamp": p.Stamp}
		}
	case "merge", "reclaim":
		result, err = applyLockedIntegration(ctx, r.svc, r.store, t, run, m.Op, p.Stamp)
		if err != nil {
			return err
		}
	case "decision", "risk", "milestone":
		base, err = r.store.ProjectPlan(ctx, managementPlanContext(p))
		if err != nil {
			return err
		}
		if base.Version != *m.Version {
			return ErrProjectDecisionVersionConflict
		}
	}
	tx, err := r.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	switch m.Op {
	case "decision", "risk", "milestone":
		next := base
		next.Roadmap = strings.TrimSpace(base.Roadmap + "\n[" + m.Op + "] " + m.Entry)
		if err = next.validate(); err != nil {
			return err
		}
		saved, err := saveDialogPlanTx(ctx, tx, managementPlanContext(p), base, next)
		if err != nil {
			return err
		}
		if !saved {
			return ErrProjectDecisionVersionConflict
		}
		result = map[string]any{"version": base.Version + 1}
	case "cancel_check", "reschedule":
		var body string
		err = tx.QueryRowContext(ctx, `SELECT payload_json FROM router_events WHERE id=? AND task_id=? AND root_id=? AND run_id=? AND status='pending' AND kind='scheduled_check'`, m.EventID, t.ID, t.RootID, p.Args.RunID).Scan(&body)
		if err != nil || projectPayloadHash(body) != p.Stamp {
			return ErrProjectActionSubmitConflict
		}
		var res sql.Result
		if m.Op == "cancel_check" {
			res, err = tx.ExecContext(ctx, `UPDATE router_events SET status='skipped',completed_at=? WHERE id=? AND status='pending' AND payload_json=?`, time.Now().UTC().Format(time.RFC3339Nano), m.EventID, body)
		} else {
			at, _ := time.Parse(time.RFC3339, m.At)
			res, err = tx.ExecContext(ctx, `UPDATE router_events SET payload_json=json_set(payload_json,'$.due',?) WHERE id=? AND status='pending' AND payload_json=? AND ?>unixepoch()`, at.Unix(), m.EventID, body, at.Unix())
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrProjectActionSubmitConflict
		}
		result = map[string]any{"event_id": m.EventID, "at": m.At}
	}
	if err = recordProjectEffect(ctx, tx, t.ID, p.Args.RunID, "manage"); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"action_id": p.actionID(), "op": m.Op, "check": m.Check, "run_id": p.Args.RunID, "started_at": start, "ended_at": time.Now().UTC(), "result": result})
	if err != nil {
		return err
	}
	if err = insertTaskEvent(ctx, tx, TaskEvent{ID: "management:" + p.actionID(), TaskID: t.ID, Type: "project_management", Payload: string(payload), CreatedAt: time.Now().UTC()}); err != nil {
		return err
	}
	return tx.Commit()
}

func managementPlanContext(p projectCloseoutProposal) ProjectContext {
	return ProjectContext{RootID: p.Ref.RootID, RootInstance: p.Ref.RootInstance, ProjectID: p.Ref.ProjectID, Revision: p.Ref.Revision, NodeID: p.Ref.NodeID, OwnerID: p.Owner, ContextKey: ProjectMainContextKey, Ref: p.Ref}
}

func checkManagementPlan(ctx context.Context, s *TaskStore, p projectCloseoutProposal) error {
	m := p.Args.Management
	if m == nil || m.Version == nil {
		return nil
	}
	base, err := s.ProjectPlan(ctx, managementPlanContext(p))
	if err != nil {
		return err
	}
	if base.Version != *m.Version {
		return ErrProjectDecisionVersionConflict
	}
	base.Roadmap = strings.TrimSpace(base.Roadmap + "\n[" + m.Op + "] " + m.Entry)
	return base.validate()
}
