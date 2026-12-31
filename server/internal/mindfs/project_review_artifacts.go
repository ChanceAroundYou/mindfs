package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
)

// Whole-commit review permits exploration. Only completely observed files
// in the approved commit may subsequently be registered as artifacts.
func requiredReviewFiles(run *Runflow) []string {
	var files []string
	if run != nil && run.Graph.Completion != nil {
		for _, req := range run.Graph.Completion.Requirements {
			if req.Kind == CompletionKindFileExists {
				files = append(files, req.Path)
			}
		}
	}
	return files
}

func (r *projectReviewReads) record(ctx context.Context, store *TaskStore, action string, base ProjectDeliveryBaseline, run *Runflow) error {
	if base.NonfileDigest != "" || base.Scope != "" {
		return nil
	}
	if base.DirectFiles != "" {
		return r.verify(ProjectDeliveryBaseline{Scope: base.DirectFiles})
	}
	if !base.Git || run == nil {
		return errors.New("project review: missing file baseline")
	}
	var files []string
	for name := range r.pages {
		raw, _ := json.Marshal([]string{name})
		if r.verify(ProjectDeliveryBaseline{Scope: string(raw)}) == nil {
			files = append(files, name)
		}
	}
	if len(files) == 0 {
		return errors.New("project review: no complete file read")
	}
	if required := requiredReviewFiles(run); len(required) > 0 {
		raw, _ := json.Marshal(required)
		if err := r.verify(ProjectDeliveryBaseline{Scope: string(raw)}); err != nil {
			return err
		}
	}
	sort.Strings(files)
	raw, _ := json.Marshal(files)
	if _, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_review_artifacts(action_id TEXT PRIMARY KEY, paths_json TEXT NOT NULL)`); err != nil {
		return err
	}
	_, err := store.db.ExecContext(ctx, `INSERT INTO project_review_artifacts(action_id,paths_json) VALUES(?,?)`, action, string(raw))
	return err
}

func verifyReviewedArtifacts(ctx context.Context, store *TaskStore, v ProjectDeliveryReview, run *Runflow, items []AcceptanceItemInput) error {
	if run == nil || !v.Baseline.Git || v.Baseline.Scope != "" || v.Baseline.NonfileDigest != "" {
		return nil
	}
	var raw string
	var files []string
	if err := store.db.QueryRowContext(ctx, "SELECT paths_json FROM project_review_artifacts WHERE action_id=?", v.ActionID).Scan(&raw); err != nil || json.Unmarshal([]byte(raw), &files) != nil {
		return errors.New("project closeout: missing read receipt; request scoped review with delivery_files")
	}
	seen := map[string]bool{}
	for _, name := range files {
		seen[name] = true
	}
	accepted := map[string]bool{}
	args := []string{"ls-files", "--error-unmatch", "--"}
	for _, item := range items {
		if item.NodeID != "" || item.EvidenceClass != AcceptanceArtifact || !seen[item.EvidenceRef] {
			return fmt.Errorf("project closeout: artifact %q not fully reviewed in task workspace; supply delivery_files", item.EvidenceRef)
		}
		accepted[item.EvidenceRef] = true
		args = append(args, ":(literal)"+filepath.ToSlash(item.EvidenceRef))
	}
	for _, name := range requiredReviewFiles(run) {
		if !accepted[name] {
			return fmt.Errorf("project closeout: missing required artifact %q", name)
		}
	}
	path := store.root.RootPath
	task, err := readAcceptanceTask(ctx, store, v.TaskID)
	if err != nil {
		return err
	}
	if task.WorktreePath != "" {
		path = task.WorktreePath
	}
	if _, err := projectBaselineGit(ctx, path, args...); err != nil {
		return errors.New("project closeout: artifact not in reviewed Git commit")
	}
	return nil
}
