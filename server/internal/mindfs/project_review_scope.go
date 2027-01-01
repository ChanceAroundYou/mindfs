package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

type projectReviewSnapshot struct {
	Revision int
	Graph    string
	Baseline ProjectDeliveryBaseline
}

func scanProjectReview(row scanner) (ProjectDeliveryReview, error) {
	var out ProjectDeliveryReview
	var sel, base, findings string
	err := row.Scan(&out.ActionID, &out.TaskID, &out.RunID, &out.Status, &sel, &base, &out.RunRevision, &out.GraphHash, &findings, &out.Error, &out.UpdatedAt)
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal([]byte(sel), &out.Selection); err != nil {
		return out, err
	}
	if err = json.Unmarshal([]byte(base), &out.Baseline); err != nil {
		return out, err
	}
	err = json.Unmarshal([]byte(findings), &out.Findings)
	return out, err
}

const projectReviewCols = `action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,findings_json,error,updated_at`

func projectReviewBaseline(ctx context.Context, path string, task Task, run *Runflow, a projectCloseoutArgs) (ProjectDeliveryBaseline, error) {
	var zero ProjectDeliveryBaseline
	if run == nil && a.DirectReply {
		return ProjectDeliveryBaseline{DirectReply: true, Root: path}, nil
	}
	if run == nil && len(a.DirectFiles) > 0 {
		// Direct files already bind their full content. Tracked files can also
		// use a branch scope. Preserve strict handling for ignored deliverables.
		if base, err := CaptureScopedProjectDeliveryBaseline(ctx, path, a.DirectFiles); err == nil && base.Git && filepath.Clean(path) == filepath.Clean(base.Root) {
			return base, nil
		}
	}
	if len(a.DeliveryFiles) == 0 {
		return CaptureProjectDeliveryBaseline(ctx, path)
	}
	if run == nil || len(a.DeliveryFiles)+len(a.DependencyFiles) > projectReviewFileLimit {
		return zero, ErrProjectActionSubmitInvalid
	}
	if c := run.Graph.Completion; c != nil {
		for _, req := range c.Requirements {
			if req.Kind == CompletionKindFileExists && !slices.Contains(a.DeliveryFiles, req.Path) {
				return zero, fmt.Errorf("project review: missing required delivery %q", req.Path)
			}
		}
	}
	target, err := resolveRouterReadRoot(&RouterReadBoundary{}, RouterReadAuthorization{RootID: task.RootID, TaskID: task.ID, RootPath: path})
	if err != nil {
		return zero, err
	}
	files := slices.Concat(a.DeliveryFiles, a.DependencyFiles)
	for _, f := range files {
		resolved, err := target.resolvePath(f, routerReadResolveOptions{requireRegular: true})
		if err != nil || len(f) > 1024 || truncateRouterText(strings.TrimSpace(f), acceptanceRefLimit) != f || resolved.Rel != f {
			return zero, fmt.Errorf("project review: inaccessible or invalid file %q", f)
		}
	}
	base, err := CaptureScopedProjectDeliveryBaseline(ctx, path, files)
	if err != nil {
		return zero, err
	}
	if !base.Git || filepath.Clean(path) != filepath.Clean(base.Root) {
		return zero, errors.New("project review: scoped delivery requires the task Git root")
	}
	delivery := slices.Clone(a.DeliveryFiles)
	slices.Sort(delivery)
	raw, _ := json.Marshal(delivery)
	base.DeliveryFiles = string(raw)
	return base, nil
}

// A retry or a new requirement may change the meaning of an unchanged tree.
func projectReviewInputs(ctx context.Context, store *TaskStore, task Task, run *Runflow) (string, error) {
	nodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return "", err
	}
	var origin projectReviewOrigin
	events, err := store.ListEvents(ctx, task.ID)
	if err != nil {
		return "", err
	}
	for _, event := range events {
		if event.Type == "task_created" {
			origin = parseProjectReviewOrigin(event.Payload)
			break
		}
	}
	edit, err := projectTaskEditStateForTask(ctx, store, task)
	if err != nil {
		return "", err
	}
	return projectReviewInputsDigest(task, latestUserMessageBody(ctx, store, task.ID), origin.withTaskEdit(edit), nodes, nil), nil
}

func projectReviewInputsDigest(task Task, latest string, origin projectReviewOrigin, nodes []RunflowNode, old *RunflowNode) string {
	inputs := []any{task.ID, task.Name, task.WorktreePath, task.WorktreeRootID, latest}
	if edit := origin.edit; edit != nil {
		inputs = append(inputs, []any{"project_task_edit", edit.Revision, edit.Goal, edit.Acceptance})
	}
	if strings.TrimSpace(origin.Split.Goal) != "" {
		inputs = append(inputs, []any{origin.Input, origin.Split})
	}
	for _, node := range nodes {
		if old != nil && node.ID == old.ID && node.RunID == old.RunID {
			node = *old
		}
		inputs = append(inputs, []any{node.ID, node.ExecutionGen, node.Status, node.Output})
	}
	return projectIntakeDigest(inputs)
}

func verifyProjectReviewInputs(ctx context.Context, store *TaskStore, task Task, run *Runflow, base ProjectDeliveryBaseline) error {
	if base.ReportID != "" || base.ReportDigest != "" {
		if _, err := verifyReviewReport(ctx, store, task, run, base); err != nil {
			return err
		}
	}
	if base.Inputs == "" {
		return nil
	}
	if run == nil {
		return ErrProjectActionSubmitConflict
	}
	now, err := projectReviewInputs(ctx, store, task, run)
	if err != nil {
		return err
	}
	if now != base.Inputs {
		return errors.New("project review: task requirements or node evidence changed; inspect the current attempt")
	}
	return nil
}

// Compare every approved field. Only the HEAD of a verified scoped delivery
// may advance, and only on the same branch and with unchanged file contents.
func sameReviewSnapshot(ctx context.Context, old, now projectReviewSnapshot) bool {
	if old == now {
		return true
	}
	if old.Baseline.Scope == "" {
		return false
	}
	now.Baseline.Commit = old.Baseline.Commit
	return old == now && VerifyProjectDeliveryBaseline(ctx, now.Baseline.Root, old.Baseline) == nil
}

func projectPriorReview(ctx context.Context, svc *Service, root string, a projectCloseoutArgs, stamp string) (string, error) {
	var now projectReviewSnapshot
	if err := json.Unmarshal([]byte(stamp), &now); err != nil {
		return "", err
	}
	v, err := svc.ProjectDeliveryReviewStatus(ctx, root, a.TaskID, a.RunID)
	if err != nil {
		return "", err
	}
	same := v.Status != "not_requested" && sameReviewSnapshot(ctx, projectReviewSnapshot{v.RunRevision, v.GraphHash, v.Baseline}, now)
	if a.RetryOf != "" {
		if !same || v.ActionID != a.RetryOf || v.Status != "failed" || a.Reviewer == nil || *a.Reviewer != v.Selection {
			return "", errors.New("project review: retry must match the reviewer and current failed receipt")
		}
		return "", nil
	}
	state, next := "", ""
	switch {
	case v.Status == "running":
		state, next = "review_running", "等待原复核结果，勿重复提交。"
	case v.Status == "unknown":
		// Unknown is not a verdict. Keep a live owner from being duplicated,
		// while a new explicit project_review request gets its own action and
		// current snapshot; the old receipt remains immutable.
		if _, active := runningProjectDeliveryReviews.Load(root + "\x00" + v.ActionID); active {
			state, next = "review_running", "原复核仍在执行，等待其回执。"
			break
		}
		return "", nil
	case !same:
		return "", nil
	case a.RunID != "" && (v.Status == "failed" || v.Status == "passed"):
		store, err := svc.taskStore(root)
		if err != nil {
			return "", err
		}
		evidence, err := readReviewEvidence(ctx, store, v)
		if err != nil {
			return "", err
		}
		switch {
		case evidence.legacy(v):
			return "", nil
		case v.Status == "failed":
			if evidence.retryable(v) {
				return "", nil
			}
			state, next = "review_reused", "本版本已有复核结论。查询 project_inspect(view=review)，仅使用返回的 repair_source；无来源时按 repair_next 处理。"
		case evidence.ownerRepair:
			state, next = "review_reused", "负责人仍判返修。核对分歧和新证据，不得直接完成或重复复核。"
		case a.Reviewer != nil && v.Selection == *a.Reviewer || evidence.Refresh:
			state, next = "review_reused", "沿用原回执，直接尝试 project_complete_task。"
		default:
			return "", nil
		}
	case v.Status == "passed" && a.Reviewer != nil && v.Selection == *a.Reviewer:
		state, next = "review_reused", "沿用原回执，直接尝试 project_complete_task。"
	default:
		return "", nil
	}
	detail, _ := redactRouterReadContent(v.Error)
	detail, _ = truncateRouterReadContent(detail, 1000)
	raw, err := json.Marshal(map[string]any{"state": state, "action_id": v.ActionID, "status": v.Status, "task_id": a.TaskID, "run_id": a.RunID, "started": false, "next": next, "reason": strings.TrimSpace(detail)})
	return string(raw), err
}

func validateReviewResume(ctx context.Context, svc *Service, p projectCloseoutProposal, stamp string) error {
	var old, now projectReviewSnapshot
	if json.Unmarshal([]byte(p.Stamp), &old) != nil || json.Unmarshal([]byte(stamp), &now) != nil || !sameReviewSnapshot(ctx, old, now) {
		return fmt.Errorf("%w: review inputs changed", ErrProjectActionSubmitConflict)
	}
	reply, err := projectPriorReview(ctx, svc, p.Ref.RootID, p.Args, stamp)
	if err != nil {
		return err
	}
	if reply != "" {
		return fmt.Errorf("%w: %s", ErrProjectActionSubmitConflict, reply)
	}
	return nil
}

// Creation events keep the user request and the Router's per-card goal separate.
type projectReviewOrigin struct {
	edit   *projectTaskEditState
	Input  string           `json:"input"`
	Intake bool             `json:"project_intake"`
	Split  ProjectTaskSplit `json:"project_split"`
}

const projectSplitGuidance = "原始要求提供上下文。按本卡独立交付范围验收，保留用户约束和针对本卡的补充要求。其他子任务的责任不计入本卡缺口。拆分目标中负责人追加的口头工作汇报不自动构成额外报告文件要求。本次复核通过后才由负责人办理的验收、完成和归档，不能作为本次复核的前置条件。用户明确要求随成果提交的报告、核验凭据仍须逐项核对。"

func parseProjectReviewOrigin(raw string) projectReviewOrigin {
	var origin projectReviewOrigin
	if json.Unmarshal([]byte(raw), &origin) != nil {
		return projectReviewOrigin{}
	}
	return origin
}

func reviewRequirements(events []TaskEvent) (requests, goals []string, missing bool) {
	for _, event := range events {
		if event.Type != "task_created" {
			continue
		}
		origin := parseProjectReviewOrigin(event.Payload)
		if strings.TrimSpace(origin.Input) == "" {
			missing = true
		}
		requests = append(requests, origin.Input)
		if strings.TrimSpace(origin.Split.Goal) != "" {
			goals = append(goals, origin.Split.Goal)
		}
	}
	return requests, goals, missing || len(requests) == 0
}

func ownerReviewHistory(ctx context.Context, store *TaskStore, id, run string) ([]ProjectDeliveryReview, error) {
	var exists bool
	if err := store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name='project_delivery_reviews' AND type='table')").Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, "SELECT "+projectReviewCols+" FROM project_delivery_reviews WHERE task_id=? AND run_id=? ORDER BY rowid", id, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []ProjectDeliveryReview
	for rows.Next() {
		r, err := scanProjectReview(rows)
		if err != nil {
			return nil, err
		}
		history = append(history, r)
	}
	return history, rows.Err()
}

// Only a committed plan changes the review identity. Preserve byte-for-byte
// compatibility with receipts from tasks that have never been edited.
func (origin projectReviewOrigin) withTaskEdit(edit projectTaskEditState) projectReviewOrigin {
	if edit.Revision > 0 {
		origin.edit = &edit
	}
	return origin
}
