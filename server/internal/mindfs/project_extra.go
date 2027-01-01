package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func validateProjectExtra(kind string, a *projectCloseoutArgs) error {
	if kind != "review" && a.Reviewer != nil || kind != "schedule_check" && (a.At != "" || a.Reason != "") {
		return ErrProjectActionSubmitInvalid
	}
	switch kind {
	case "review":
		if a.Reviewer == nil || a.Reviewer.Agent != "codex" || !projectHintID(a.Reviewer.Model) || a.Reviewer.Effort == "" {
			return ErrProjectActionSubmitInvalid
		}
	case "schedule_check":
		at, err := time.Parse(time.RFC3339, a.At)
		if err != nil || strings.TrimSpace(a.Reason) == "" || len(a.Reason) > 1024 {
			return ErrProjectActionSubmitInvalid
		}
		a.At = at.UTC().Format(time.RFC3339)
	}
	return nil
}

func projectFutureCheckError() error {
	return fmt.Errorf("scheduled check must be in the future (server time %s). Use the correct RFC3339 offset. For a running review wait for its event", time.Now().UTC().Format(time.RFC3339))
}

func projectExtraStamp(ctx context.Context, svc *Service, store *TaskStore, kind string, task Task, run *Runflow, a projectCloseoutArgs) (string, error) {
	if kind == "schedule_check" {
		due, err := time.Parse(time.RFC3339, a.At)
		if err != nil || due.Unix() <= time.Now().Unix() {
			return "", projectFutureCheckError()
		}
		return run.ID, nil
	}
	v := a.Reviewer
	if v == nil || svc.ProjectReviewAllowed == nil || !svc.ProjectReviewAllowed(*v) {
		return "", errors.New("unavailable reviewer model or effort")
	}
	path := task.WorktreePath
	if path == "" {
		path = store.root.RootPath
	}
	if task.WorktreeMissing || task.CreateWorktree && task.WorktreePath == "" {
		return "", errors.New("project review: task worktree missing")
	}
	baseline, err := projectReviewBaseline(ctx, path, task, run, a)
	if err != nil {
		return "", err
	}
	revision, graph := 0, ""
	if run == nil {
		baseline.DirectReply = a.DirectReply
		baseline, err = bindDirectReview(ctx, store, task, path, a.DirectFiles, baseline)
		if err != nil {
			return "", err
		}
	} else {
		revision, graph = run.Revision, WorkflowGraphHash(run.Graph)
		baseline.Inputs, err = projectReviewInputs(ctx, store, task, run)
		if err != nil {
			return "", err
		}
		if a.ReportMessageID != "" {
			baseline.ReportID = a.ReportMessageID
			report, err := readReviewReport(ctx, store, task, run, baseline.ReportID)
			if err != nil {
				return "", err
			}
			baseline.ReportDigest = projectIntakeDigest(report)
		}
		baseline.NonfileDigest = projectNonfileDigest(projectNonfileCandidates(ctx, store, task.ID, run.ID))
	}
	if baseline.ReportID != "" && (!baseline.Git || baseline.NonfileDigest != "") {
		return "", errReviewReport
	}
	if baseline.NonfileDigest != "" && !baseline.Git {
		baseline.Root = path
	}
	if !baseline.Git && baseline.NonfileDigest == "" && baseline.DirectDigest == "" || baseline.Dirty {
		return "", errors.New("independent review requires a clean Git commit")
	}
	snapshot, err := json.Marshal(struct {
		Revision int
		Graph    string
		Baseline ProjectDeliveryBaseline
	}{revision, graph, baseline})
	return string(snapshot), err
}

func (r *projectActionResume) applyProjectExtra(ctx context.Context, p projectCloseoutProposal, task Task, run *Runflow) error {
	a := p.Args
	if p.Kind == "schedule_check" {
		due, err := time.Parse(time.RFC3339, a.At)
		if err != nil {
			return err
		}
		body, err := json.Marshal(map[string]any{"due": due.Unix(), "excerpt": a.Reason, "action_id": p.actionID(), "cutover_generation": p.Generation})
		if err != nil {
			return err
		}
		key := "project-check:" + p.actionID()
		event, _, err := NewRouterStore(r.store.db).InsertEvent(ctx, RouterEvent{RootID: task.RootID, TaskID: task.ID, RunID: run.ID, Kind: RouterEventScheduledCheck, InstanceKey: key, TurnID: routerEventTurnID(task.ID, RouterEventScheduledCheck, key), PayloadJSON: string(body)})
		if err == nil && event.PayloadJSON != string(body) {
			return ErrProjectActionSubmitConflict
		}
		return err
	}
	var expected struct{ Baseline ProjectDeliveryBaseline }
	if err := json.Unmarshal([]byte(p.Stamp), &expected); err != nil {
		return err
	}
	if err := VerifyProjectDeliveryBaseline(ctx, expected.Baseline.Root, expected.Baseline); err != nil {
		return err
	}
	return r.svc.startProjectDeliveryReview(ctx, task.RootID, task.ID, runIDOf(run), p.actionID(), *a.Reviewer, expected.Baseline, &r.ask, a.RetryOf)
}

func projectReviewLabel(stamp string) string {
	var expected struct{ Baseline ProjectDeliveryBaseline }
	if json.Unmarshal([]byte(stamp), &expected) != nil {
		return "invalid snapshot"
	}
	if expected.Baseline.ReportID != "" {
		return fmt.Sprintf("commit %s 交付 %s 核验范围 %s 附工作台答复 %s", expected.Baseline.Commit, expected.Baseline.DeliveryFiles, expected.Baseline.Scope, expected.Baseline.ReportID)
	}
	if expected.Baseline.DeliveryFiles != "" {
		return fmt.Sprintf("commit %s 交付 %s 核验范围 %s", expected.Baseline.Commit, expected.Baseline.DeliveryFiles, expected.Baseline.Scope)
	}
	if expected.Baseline.DirectReply {
		return "确认只验收本次历史回复正文，不含代码或文件交付。"
	}
	if expected.Baseline.DirectDigest != "" {
		return "历史对话交付 " + expected.Baseline.DirectFiles
	}
	if expected.Baseline.NonfileDigest != "" {
		return strings.TrimSpace("非文件交付 " + expected.Baseline.Commit)
	}
	return fmt.Sprintf("commit %s", expected.Baseline.Commit)
}
