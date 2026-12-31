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

// This receipt is separate from acceptance. An external check describes
// evidence, not a successful required review or a completed Run.
type projectDisposition struct {
	Kind          string `json:"kind"`
	Version       string `json:"version"`
	Basis         string `json:"basis"`
	Evidence      string `json:"evidence"`
	Risk          string `json:"risk"`
	RelatedTaskID string `json:"related_task_id,omitempty"`
	Report        string `json:"report,omitempty"`
	Commit        string `json:"commit,omitempty"`
}

func (d *projectDisposition) cancels() bool {
	return d != nil && (d.Kind == "superseded" || d.Kind == "terminated")
}
func (d *projectDisposition) forced() bool   { return d != nil && d.Kind == "force_close" }
func (d *projectDisposition) terminal() bool { return d.cancels() || d.forced() }
func dispositionSchema() map[string]any {
	props := map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"external_verified", "superseded", "terminated", "risk", "force_close"}}}
	for _, key := range []string{"version", "basis", "evidence", "risk", "related_task_id", "report", "commit"} {
		props[key] = map[string]any{"type": "string"}
	}
	return objectSchema(props, []string{"kind", "version", "basis", "evidence", "risk"})
}

func (d *projectDisposition) validate(id string) error {
	if d == nil || len(d.Version) != 64 {
		return ErrProjectActionSubmitInvalid
	}
	for _, v := range []string{d.Basis, d.Evidence, d.Risk} {
		if strings.TrimSpace(v) == "" || len(v) > 3000 || strings.ContainsRune(v, 0) {
			return ErrProjectActionSubmitInvalid
		}
		if _, sensitive := redactRouterReadContent(v); sensitive {
			return ErrRouterReadSensitive
		}
	}
	if d.RelatedTaskID == id || len(d.RelatedTaskID) > 200 {
		return ErrProjectActionSubmitInvalid
	}
	switch d.Kind {
	case "external_verified":
		if d.RelatedTaskID == "" || !projectRoutineDocRef(d.Report) || len(d.Report) > 512 || len(d.Commit) != 40 || !routerReadCommitPattern.MatchString(d.Commit) {
			return ErrProjectActionSubmitInvalid
		}
		return nil
	case "superseded":
		if d.RelatedTaskID == "" {
			return ErrProjectActionSubmitInvalid
		}
	case "terminated", "risk", "force_close":
		if d.RelatedTaskID != "" {
			return ErrProjectActionSubmitInvalid
		}
	default:
		return ErrProjectActionSubmitInvalid
	}
	if d.Report != "" || d.Commit != "" {
		return ErrProjectActionSubmitInvalid
	}
	return nil
}

func projectDispositionVersion(ctx context.Context, s *TaskStore, task Task, run *Runflow) (string, error) {
	return dispositionVersionFor(ctx, s.db, task, run)
}
func dispositionVersionFor(ctx context.Context, q messageQueueExecer, task Task, run *Runflow) (string, error) {
	var cursor int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(rowid),0) FROM task_events WHERE task_id=? AND type IN ('project_disposition','task_created','user_message','reopened')`, task.ID).Scan(&cursor); err != nil {
		return "", err
	}
	var nodes []RunflowNode
	var err error
	if run != nil {
		nodes, err = listRunflowNodes(ctx, q, run.ID)
		if err != nil {
			return "", err
		}
	}
	f, err := readReviewFence(ctx, q, task.ID, runIDOf(run))
	if err != nil {
		return "", err
	}
	facts := []any{f.revision, task.ID, task.RootID, task.Status, task.UpdatedAt, task.WorktreePath, task.ArchivedAt, run, nodes, cursor}
	seal, err := scanStopScope(q.QueryRowContext(ctx, stopScopeSelect+" WHERE scope_id=? AND state IN ('sealed','confirmed')", "terminal:"+task.ID))
	if err == nil {
		facts = append(facts, seal)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return projectIntakeDigest(facts), nil
}

func checkProjectDisposition(ctx context.Context, svc *Service, s *TaskStore, task Task, run *Runflow, d *projectDisposition) (string, error) {
	if err := d.validate(task.ID); err != nil {
		return "", err
	}
	stamp, err := projectDispositionVersion(ctx, s, task, run)
	if err != nil {
		return "", err
	}
	if stamp != d.Version {
		return "", fmt.Errorf("%w: inspect current disposition_version", ErrProjectActionSubmitConflict)
	}
	if d.cancels() {
		if task.Status != StatusPending {
			return "", ErrWorkflowTurnActive
		}
		if err := dispositionQuiet(ctx, s.db, task.ID); err != nil {
			return "", err
		}
	}
	if d.forced() {
		if _, err := forceCloseIdle(ctx, svc, s, task); err != nil {
			return "", err
		}
	}
	if d.RelatedTaskID != "" {
		var matches int
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_task_routes a JOIN project_task_routes b ON
 a.phase='active' AND a.owner_id=b.owner_id AND a.node_id=b.node_id AND a.root_id=b.root_id AND a.project_id=b.project_id AND a.root_instance=b.root_instance AND a.binding_revision=b.binding_revision
 WHERE a.root_id=? AND a.task_id=? AND b.task_id=? AND b.phase='active'`, task.RootID, task.ID, d.RelatedTaskID).Scan(&matches)
		if err != nil || matches != 1 {
			return "", ErrProjectCutoverTargetMismatch
		}
		other, err := s.GetTask(ctx, d.RelatedTaskID)
		if err != nil || other.RootID != task.RootID || other.Status == StatusCancelled {
			return "", ErrProjectCutoverTargetMismatch
		}
		stamp += ":" + projectIntakeDigest([]any{other.ID, other.UpdatedAt, other.Status})
		if d.Kind == "external_verified" {
			if err := verifyDispositionReport(ctx, s, task, other, d); err != nil {
				return "", err
			}
		}
	}
	return stamp, nil
}

func verifyDispositionReport(ctx context.Context, s *TaskStore, task, other Task, d *projectDisposition) error {
	main := &routerReadTarget{root: s.root.RootPath, auth: RouterReadAuthorization{RootID: other.RootID, RootPath: s.root.RootPath}}
	tree, err := projectWorktreeTarget(ctx, s, main, other.ID, "")
	if err != nil {
		return err
	}
	p, err := tree.resolvePath(d.Report, routerReadResolveOptions{requireRegular: true})
	if err != nil {
		return err
	}
	head, err := CaptureProjectDeliveryBaseline(ctx, tree.root)
	if err != nil || !head.Git || head.Dirty || head.Commit != d.Commit {
		return ErrProjectActionSubmitConflict
	}
	text, err := ownerGitOutput(ctx, tree.root, "show", head.Commit+":"+p.Rel)
	if err != nil || len(strings.TrimSpace(d.Evidence)) < 10 || !citesDispositionTask(d.Evidence, task) || !strings.Contains(string(text), d.Evidence) {
		return errors.New("project disposition: cite one verbatim line naming this task from the committed report")
	}
	return nil
}

func dispositionQuiet(ctx context.Context, q queryRower, id string) error {
	return dispositionWorkQuiet(ctx, q, id, true)
}

func dispositionWorkQuiet(ctx context.Context, q queryRower, id string, blockUnknown bool) error {
	var reason string
	ownID, _ := ctx.Value(dispositionAskKey{}).(string)
	err := q.QueryRowContext(ctx, `SELECT CASE
 WHEN EXISTS(SELECT 1 FROM runflow_nodes n JOIN runflows r ON r.id=n.run_id WHERE r.task_id=? AND n.status='running') THEN 'running_node'
 WHEN EXISTS(SELECT 1 FROM stop_scope_external_jobs WHERE task_id=? AND resource_held<>0) THEN 'external_job'
 WHEN EXISTS(SELECT 1 FROM stop_scope_workers WHERE task_id=? AND state<>'revoked') THEN 'worker_bound'
 WHEN ? AND EXISTS(SELECT 1 FROM pending_asks WHERE task_id=? AND id<>? AND status='execution_unknown') THEN 'unsettled_action'
 WHEN EXISTS(SELECT 1 FROM pending_asks WHERE task_id=? AND id<>? AND status IN ('pending','answering','approved','executing')) THEN 'pending_question_or_action'
 ELSE '' END`, id, id, id, blockUnknown, id, ownID, id, ownID).Scan(&reason)
	if err != nil {
		return err
	}
	if reason != "" {
		return fmt.Errorf("%w: %s", ErrWorkflowTurnActive, reason)
	}
	return nil
}

type dispositionContextKey struct{}
type dispositionAskKey struct{}

func (r *projectActionResume) applyDisposition(ctx context.Context, p projectCloseoutProposal, task Task) error {
	d := p.Args.Disposition
	ctx = context.WithValue(ctx, dispositionContextKey{}, d)
	if d.forced() {
		return r.forceClose(ctx, p, task)
	}
	if d.cancels() {
		label := map[string]string{"superseded": "已被 " + d.RelatedTaskID + " 替代", "terminated": "已终止"}[d.Kind]
		_, err := r.svc.ApplyStopScope(ctx, StopScopeRequest{ScopeID: "disposition:" + p.actionID(), Kind: StopScopeCancelTask, RootID: task.RootID, TaskID: task.ID, RunID: p.Args.RunID, Actor: "project-owner", Reason: label + " · " + d.Basis})
		return err
	}
	tx, err := r.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := recordDispositionTx(ctx, tx, task.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func recordDispositionTx(ctx context.Context, tx *sql.Tx, id string, controls ...cancelledTargetControl) error {
	d, _ := ctx.Value(dispositionContextKey{}).(*projectDisposition)
	if d == nil {
		return nil
	}
	effect, ok := ctx.Value(projectEffectKey{}).(projectEffect)
	if !ok || effect.kind != "disposition" || effect.task != id {
		return ErrProjectActionNotAuthorized
	}
	if err := recordProjectEffect(ctx, tx, id, effect.run, "disposition"); err != nil {
		return err
	}
	var stamp string
	if d.terminal() {
		want := StatusCancelled
		if d.forced() {
			want = StatusSuccess
		}
		if err := tx.QueryRowContext(ctx, "SELECT completed_at FROM tasks WHERE id=? AND status=?", id, want).Scan(&stamp); err != nil {
			return err
		}
	}
	payload := map[string]any{"completed_at": stamp, "decision": d, "action_id": effect.action, "run_id": effect.run, "actor": effect.operator, "decided_by": effect.decidedBy}
	if len(controls) > 0 {
		payload["cancelled_target_controls"] = controls
	}
	return insertTaskEvent(ctx, tx, TaskEvent{ID: newID("event"), TaskID: id, Type: "project_disposition", Payload: eventPayload(payload), CreatedAt: time.Now().UTC()})
}

func (s *TaskStore) commitDispositionCancel(ctx context.Context, id, stamp string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET status='cancelled',updated_at=?,completed_at=? WHERE id=? AND status='pending' AND archived_at=''`, stamp, stamp, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrProjectActionSubmitConflict
	}
	if err := recordDispositionTx(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

func projectDispositionReadout(ctx context.Context, svc *Service, s *TaskStore, card Task, run *Runflow, out map[string]any) error {
	version, err := projectDispositionVersion(ctx, s, card, run)
	if err != nil {
		return err
	}
	out["disposition_version"] = version
	idle := map[string]any{"state": "idle"}
	switch {
	case card.ArchivedAt != "" || isTerminalStatus(card.Status):
		idle["state"] = "terminal"
	case !durableDispositionTarget(svc.taskPilot(card.RootID, card.ID)):
		idle["state"] = "owner_required"
	default:
		if controls, e := forceCloseIdle(ctx, svc, s, card); e != nil {
			if errors.Is(e, ErrWorkflowTurnActive) || errors.Is(e, ErrTaskSessionRunning) {
				idle["state"] = "busy"
				idle["reason"] = e.Error()
			} else {
				idle["state"] = "unknown"
			}
		} else if len(controls) > 0 {
			idle["cancelled_target_controls"] = controls
		}
	}
	out["force_close"] = idle
	var payload string
	err = s.db.QueryRowContext(ctx, `SELECT payload_json FROM task_events WHERE task_id=? AND type='project_disposition' AND json_extract(payload_json,'$.run_id')=? ORDER BY rowid DESC LIMIT 1`, card.ID, runIDOf(run)).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved struct {
		Decision  projectDisposition
		Completed string `json:"completed_at"`
	}
	if err := json.Unmarshal([]byte(payload), &saved); err != nil {
		return err
	}
	if !saved.Decision.terminal() || (saved.Decision.forced() && card.Status == StatusSuccess || saved.Decision.cancels() && card.Status == StatusCancelled) && saved.Completed == card.CompletedAt {
		out["last_disposition"] = json.RawMessage(payload)
	}
	return nil
}

func durableDispositionTarget(p *ProjectDialogActionPilot) bool {
	return p != nil && !p.injected && p.ownerRevision > 0 && p.ExpiresAt.IsZero()
}
func hasDispositionTarget(t *ProjectContextTurn, p *ProjectDialogActionPilot) bool {
	if t.liveProjectTargets {
		return true
	}
	if t.dialogTargets == nil {
		return durableDispositionTarget(p)
	}
	for _, target := range t.dialogTargets {
		if durableDispositionTarget(target) {
			return true
		}
	}
	return false
}

func hasDispositionCancellation(ctx context.Context, s *TaskStore, t Task) bool {
	if t.Status != StatusCancelled || t.CompletedAt == "" {
		return false
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_events WHERE task_id=? AND type='project_disposition'
 AND json_extract(payload_json,'$.run_id')='' AND json_extract(payload_json,'$.decision.kind') IN ('superseded','terminated')
 AND json_extract(payload_json,'$.completed_at')=?)`, t.ID, t.CompletedAt).Scan(&ok)
	return err == nil && ok
}

func citesDispositionTask(text string, task Task) bool {
	if strings.ContainsAny(text, "\r\n") {
		return false
	}
	for _, token := range strings.FieldsFunc(text, func(r rune) bool {
		return !(r == '#' || r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) {
		if token == task.ID || task.TaskNumber > 0 && token == fmt.Sprintf("#%d", task.TaskNumber) {
			return true
		}
	}
	return false
}
