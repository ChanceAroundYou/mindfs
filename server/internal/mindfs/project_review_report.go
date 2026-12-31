package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

var errReviewReport = errors.New("project review: require a current, verified, single-task workspace reply for this run; internal events and user input are not reports")

// Only pass an explicitly referenced, bounded single-card answer. Do not
// include the user's prompt, any other turn or the internal event body.
type reviewReport struct {
	MessageID  string `json:"message_id"`
	ReplyID    string `json:"reply_id"`
	AnsweredAt string `json:"answered_at"`
	Body       string `json:"untrusted_reply"`
	Binding    string `json:"binding_digest"`
}

func readReviewReport(ctx context.Context, s *TaskStore, t Task, r *Runflow, id string) (reviewReport, error) {
	if s == nil || t.RootID != s.root.ID || r == nil || r.TaskID != t.ID || r.ID == "" || !projectHintID(id) {
		return reviewReport{}, errReviewReport
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return reviewReport{}, err
	}
	defer tx.Rollback()
	return reviewReportTx(ctx, tx, t.RootID, t.ID, r.ID, id)
}

func reviewReportTx(ctx context.Context, tx *sql.Tx, root, task, run, id string) (reviewReport, error) {
	var project, started string
	var number int
	err := tx.QueryRowContext(ctx, `SELECT p.project_id,t.task_number,r.created_at FROM project_task_routes p
 JOIN tasks t ON t.id=p.task_id AND t.root_id=p.root_id
 JOIN task_execution_engines e ON e.task_id=t.id JOIN runflows r ON r.task_id=t.id AND r.id=e.runflow_id
 WHERE p.root_id=? AND p.task_id=? AND p.phase='active' AND r.id=?`, root, task, run).Scan(&project, &number, &started)
	if err != nil {
		return reviewReport{}, errReviewReport
	}
	binding, found, err := lookupProjectContext(ctx, tx, root, project, ProjectMainContextKey)
	if err != nil || !found {
		return reviewReport{}, errReviewReport
	}
	msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx, projectDialogSelect+` WHERE id=? AND root_id=? AND project_id=? AND owner_id=? AND context_key=?`, id, root, project, binding.OwnerID, binding.ContextKey))
	if err != nil || !workspaceTaskRequest(msg) {
		return reviewReport{}, errReviewReport
	}
	answer := ProjectDialogResult{MessageID: id}
	if err := readProjectAnswerLedger(ctx, tx, binding, &answer, false); err != nil || answer.State != ProjectInboxProcessed || answer.ReplyID == "" {
		return reviewReport{}, errReviewReport
	}
	at, start := parseRouterTime(answer.answeredAt), parseRouterTime(started)
	if start.IsZero() || at.IsZero() || at.Before(start) || msg.CreatedAt.Before(start) || at.Before(msg.CreatedAt) {
		return reviewReport{}, errReviewReport
	}
	if !utf8.ValidString(answer.Body) || utf8.RuneCountInString(answer.Body) > 2048 || !projectMessageNamesOnlyTask(answer.Body, task, number) {
		return reviewReport{}, errReviewReport
	}
	if _, redacted := redactRouterReadContent(answer.Body); redacted {
		return reviewReport{}, errReviewReport
	}
	return reviewReport{id, answer.ReplyID, answer.answeredAt, answer.Body, projectIntakeDigest([]any{binding, task, run})}, nil
}

func verifyReviewReport(ctx context.Context, s *TaskStore, t Task, r *Runflow, base ProjectDeliveryBaseline) (reviewReport, error) {
	report, err := readReviewReport(ctx, s, t, r, base.ReportID)
	if err != nil || base.Inputs == "" || !base.Git || base.NonfileDigest != "" || strings.TrimSpace(base.ReportDigest) == "" || projectIntakeDigest(report) != base.ReportDigest {
		return reviewReport{}, errReviewReport
	}
	return report, nil
}

// Recheck the attested answer in the transaction that registers or seals
// this delivery. A changed reply cannot be carried across a prior approval.
func checkCurrentReportTx(ctx context.Context, tx *sql.Tx, root, task, run string) error {
	var base ProjectDeliveryBaseline
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT baseline_json FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid DESC LIMIT 1`, task, run).Scan(&raw); err != nil {
		return err
	}
	if json.Unmarshal([]byte(raw), &base) != nil {
		return ErrProjectActionSubmitConflict
	}
	if base.ReportID == "" && base.ReportDigest == "" {
		return nil
	}
	report, err := reviewReportTx(ctx, tx, root, task, run, base.ReportID)
	if err != nil || projectIntakeDigest(report) != base.ReportDigest {
		return ErrProjectActionSubmitConflict
	}
	return nil
}
