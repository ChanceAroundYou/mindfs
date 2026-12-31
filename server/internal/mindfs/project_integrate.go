package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"mindfs/server/internal/gitview"
)

// projectIntegrationSnapshot is deliberately made only from current repository and
// task facts. The serialized value is bound to the user's approval.
type projectIntegrationSnapshot struct {
	TaskID        string   `json:"task_id"`
	RunID         string   `json:"run_id"`
	Revision      int      `json:"revision"`
	Status        string   `json:"status"`
	Path          string   `json:"path"`
	Root          string   `json:"root"`
	Branch        string   `json:"branch"`
	Target        string   `json:"target"`
	SourceHead    string   `json:"source_head"`
	TargetHead    string   `json:"target_head"`
	SourceDirty   bool     `json:"source_dirty"`
	TargetDirty   bool     `json:"target_dirty"`
	Merged        bool     `json:"merged"`
	Conflict      bool     `json:"conflict"`
	ConflictFiles []string `json:"conflict_files,omitempty"`
	References    int      `json:"other_references"`
	Acceptance    string   `json:"acceptance"`
}

func projectIntegrationRead(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow) (projectIntegrationSnapshot, error) {
	var out projectIntegrationSnapshot
	if svc == nil || store == nil || run == nil || run.TaskID != task.ID {
		return out, errors.New("project integration: current run required")
	}
	current, err := store.GetTask(ctx, task.ID)
	if err != nil {
		return out, err
	}
	currentRun, err := store.RunflowForTask(ctx, task.ID)
	if err != nil {
		return out, err
	}
	if currentRun == nil || currentRun.ID != run.ID {
		return out, errors.New("project integration: run changed")
	}
	path, branch := strings.TrimSpace(current.WorktreePath), taskWorktreeBranchOf(current)
	if !current.CreateWorktree || path == "" || branch == "" {
		return out, errors.New("project integration: task worktree required")
	}
	root, err := svc.taskWorktreeMainDir(ctx, current.RootID)
	if err != nil {
		return out, err
	}
	if err = svc.assertWorktreeMatches(ctx, root, path, branch); err != nil {
		return out, err
	}
	source, err := CaptureProjectDeliveryBaseline(ctx, path)
	if err != nil || !source.Git {
		return out, fmt.Errorf("project integration: source unavailable: %v", err)
	}
	target, err := CaptureProjectDeliveryBaseline(ctx, root)
	if err != nil || !target.Git {
		return out, fmt.Errorf("project integration: target unavailable: %v", err)
	}
	targetBranch, err := gitview.CurrentBranch(ctx, root)
	if err != nil {
		return out, err
	}
	if targetBranch == "" || targetBranch == branch {
		return out, errors.New("project integration: distinct checked out target branch required")
	}
	if source.Root != path {
		return out, errors.New("project integration: source path is not worktree root")
	}
	refs, err := store.WorktreeReferenceCount(ctx, path, current.ID)
	if err != nil {
		return out, err
	}
	merged, err := gitview.BranchMergedInto(ctx, root, branch, targetBranch)
	if err != nil {
		return out, err
	}
	out = projectIntegrationSnapshot{TaskID: current.ID, RunID: run.ID, Revision: currentRun.Revision, Status: current.Status, Path: path, Root: root, Branch: branch, Target: targetBranch, SourceHead: source.Commit, TargetHead: target.Commit, SourceDirty: source.Dirty, TargetDirty: target.Dirty, Merged: merged, References: refs}
	var receipt string
	err = store.db.QueryRowContext(ctx, `SELECT COALESCE(json_extract(payload_json,'$.digest'),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=? AND json_extract(payload_json,'$.kind')='record_acceptance' ORDER BY rowid DESC LIMIT 1`, current.ID, run.ID).Scan(&receipt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	out.Acceptance = receipt
	if !merged {
		f, e := gitview.CanMergeCleanly(ctx, root, branch, targetBranch)
		if e != nil {
			return out, e
		}
		out.Conflict, out.ConflictFiles = !f.Clean, f.Files
	}
	return out, nil
}

func projectIntegrationStatus(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow) (map[string]any, error) {
	s, err := projectIntegrationRead(ctx, svc, store, task, run)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(s)
	var result map[string]any
	err = json.Unmarshal(raw, &result)
	return result, err
}

func projectIntegrationStamp(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, operation string) (string, error) {
	if operation != "merge" && operation != "reclaim" {
		return "", errors.New("project integration: invalid operation")
	}
	s, err := projectIntegrationRead(ctx, svc, store, task, run)
	if err != nil {
		return "", err
	}
	if err = projectIntegrationAllowed(ctx, svc, store, task, run, s, operation); err != nil {
		return "", err
	}
	return projectIntegrationSnapshotStamp(s, operation), nil
}

func projectIntegrationSnapshotStamp(s projectIntegrationSnapshot, operation string) string {
	raw, _ := json.Marshal(s)
	return fmt.Sprintf("%s@%s -> %s@%s:%s", s.Branch, s.SourceHead, s.Target, s.TargetHead, projectPayloadHash(operation+":"+string(raw)))
}

func projectIntegrationAllowed(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, s projectIntegrationSnapshot, operation string) error {
	if s.SourceDirty || s.TargetDirty || s.References != 0 {
		return errors.New("project integration: task must be unshared and both worktrees clean")
	}
	if s.Status == StatusCancelled {
		return errors.New("project integration: cancelled task is not an accepted delivery")
	}
	if operation == "reclaim" && s.Status != StatusSuccess {
		return errors.New("project integration: reclaim requires a completed task")
	}
	fresh, err := store.GetTask(ctx, task.ID)
	if err != nil {
		return err
	}
	if err = svc.assertNotRunning(ctx, store, fresh); err != nil {
		return err
	}
	runs, err := store.ListRunflowsForTask(ctx, task.ID)
	if err != nil {
		return err
	}
	for _, r := range runs {
		nodes, err := store.ListRunflowNodes(ctx, r.ID)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if n.Status == RunflowNodeRunning || n.Status == RunflowNodePending || svc.sessionRunning(n.SessionKey) {
				return errors.New("project integration: task has active nodes")
			}
		}
	}
	if err = requireSettledReviews(ctx, store, fresh, run); err != nil {
		return err
	}
	// A persisted acceptance proposal must cover the exact source commit.
	var action, digest string
	err = store.db.QueryRowContext(ctx, `SELECT json_extract(payload_json,'$.action_id'),json_extract(payload_json,'$.digest') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=? AND json_extract(payload_json,'$.kind')='record_acceptance' ORDER BY rowid DESC LIMIT 1`, task.ID, run.ID).Scan(&action, &digest)
	if err != nil || digest == "" || digest != s.Acceptance {
		return errors.New("project integration: applied acceptance required")
	}
	snap, err := loadProjectActionSnapshot(ctx, store, ProjectActionIntentRequestID(action))
	if err != nil || projectPayloadHash(snap.Payload) != digest {
		return errors.New("project integration: invalid acceptance receipt")
	}
	var proposal projectCloseoutProposal
	if json.Unmarshal([]byte(snap.Payload), &proposal) != nil || proposal.Kind != "record_acceptance" || proposal.Args.TaskID != task.ID || proposal.Args.RunID != run.ID || proposal.Args.ActionSeq == nil || proposal.actionID() != action || (proposal.Args.OwnerDecision != nil && proposal.Args.OwnerDecision.Outcome != "complete") {
		return errors.New("project integration: invalid acceptance proposal")
	}
	accepted := false
	for _, part := range strings.Split(proposal.Stamp, ":") {
		if part == s.SourceHead {
			accepted = true
		}
	}
	if !accepted {
		return errors.New("project integration: source commit differs from acceptance")
	}
	if operation == "merge" && s.Conflict {
		return errors.New("project integration: merge has conflicts")
	}
	if operation == "reclaim" && !s.Merged {
		return errors.New("project integration: source must already be merged")
	}
	if operation == "reclaim" { // Git may remove ignored files on worktree removal. Refuse those too: the
		// standard finish path intentionally cleans tool state and is not suitable here.
		ignored, err := projectBaselineGit(ctx, s.Path, "status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching")
		if err != nil {
			return err
		}
		if len(ignored) != 0 {
			return errors.New("project integration: worktree contains ignored or untracked data")
		}
	}
	return nil
}

// Lock before recording any decision or claim. Contention must fail as
// "busy", never as an operation with an unknown Git result.
func lockProjectIntegration(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, operation, stamp string) (func(), error) {
	initial, err := projectIntegrationRead(ctx, svc, store, task, run)
	if err != nil {
		return nil, err
	}
	if projectIntegrationSnapshotStamp(initial, operation) != stamp {
		return nil, ErrProjectActionSubmitConflict
	}
	gate, err := svc.writerGateForWrite()
	if err != nil {
		return nil, err
	}
	finish, err := svc.acquireTaskFinish(task.RootID, task.ID)
	if err != nil {
		return nil, err
	}
	ok, root := gate.TryAcquireWorkspace(initial.Root, initial.Target)
	if !ok {
		finish()
		return nil, ErrWorkflowTurnActive
	}
	ok, source := gate.TryAcquireWorkspace(initial.Path, initial.Branch)
	if !ok {
		root()
		finish()
		return nil, ErrWorkflowTurnActive
	}
	release := func() { source(); root(); finish() }
	current, err := projectIntegrationStamp(ctx, svc, store, task, run, operation)
	if err != nil {
		release()
		return nil, err
	}
	if stamp == "" || current != stamp {
		release()
		return nil, ErrProjectActionSubmitConflict
	}
	return release, nil
}

// Called with both workspace writers held through the receipt commit.
func applyLockedIntegration(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, operation, stamp string) (map[string]any, error) {
	s, err := projectIntegrationRead(ctx, svc, store, task, run)
	if err != nil {
		return nil, err
	}
	// The second read also checks the state immediately before the Git operation.
	if projectIntegrationSnapshotStamp(s, operation) != stamp {
		return nil, errors.New("project integration: approval is stale")
	}
	if operation == "merge" {
		result, err := gitview.MergeBranch(ctx, gitview.MergeOptions{Source: s.Branch, Target: s.Target, MainDir: s.Root, WorktreePath: s.Path})
		if err != nil {
			return nil, svc.handleTaskWorktreeMergeError(ctx, store, task, s.Branch, err)
		}
		return map[string]any{"merged": result.Merged, "commit": result.Commit, "source_head": s.SourceHead, "target_head": s.TargetHead}, nil
	}
	if err = gitview.RemoveWorktree(ctx, s.Path); err != nil {
		return nil, err
	}
	if err = closeTaskWorktreeEntries(ctx, store, task.ID, s.Path, s.Branch, s.TargetHead); err != nil {
		return nil, err
	}
	if err = store.ClearWorktreeRefs(ctx, task.ID); err != nil {
		return nil, err
	}
	svc.mu.Lock()
	mover := svc.worktreeSessionsMover
	svc.mu.Unlock()
	moved := 0
	var warnings []string
	if mover != nil {
		moved, warnings = mover(ctx, task.RootID, task.ID, s.Path)
	}
	return map[string]any{"worktree_removed": true, "branch_retained": s.Branch, "sessions_moved": moved, "session_warnings": warnings}, nil
}
