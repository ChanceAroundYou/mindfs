package mindfs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// ownerRunNodeWorktreeClues reports current-Run registry rows as leads for
// inspection. A clue never establishes that the node's work was delivered.
func ownerRunNodeWorktreeClues(ctx context.Context, store *TaskStore, task Task, run *Runflow, nodes []RunflowNode) ([]map[string]any, error) {
	entries, err := store.ListWorktreeEntries(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, node := range nodes {
		if node.RunID != run.ID || node.WorktreeID == "" && node.WorktreePath == "" && node.WorktreeBranch == "" {
			continue
		}
		clue := map[string]any{
			"worktree_id": node.WorktreeID,
			"node_id":     node.ID,
			"status":      node.Status,
		}
		var found *WorktreeEntry
		for i := range entries {
			if entries[i].WorktreeID == node.WorktreeID {
				if found != nil {
					found = nil
					break
				}
				found = &entries[i]
			}
		}
		if found == nil || found.TaskID != task.ID || found.RootID != "" && found.RootID != task.RootID ||
			found.RunflowNodeID != node.ID || found.Path == "" || found.Branch == "" || !filepath.IsAbs(found.Path) ||
			node.WorktreePath != found.Path || node.WorktreeBranch != found.Branch {
			clue["registration"] = "invalid_or_missing"
			out = append(out, clue)
			continue
		}
		clue["registration"] = "matched"
		clue["branch"] = found.Branch
		clue["worktree_status"] = found.State
		if found.State != WorktreeStateActive {
			clue["commit_status"] = "not_checked_non_active"
			out = append(out, clue)
			continue
		}
		main := &routerReadTarget{root: store.root.RootPath, auth: RouterReadAuthorization{RootID: task.RootID, RootPath: store.root.RootPath}}
		target, targetErr := projectWorktreeTarget(ctx, store, main, task.ID, node.WorktreeID)
		if targetErr != nil || target.root != filepath.Clean(found.Path) {
			clue["registration"] = "invalid_or_unreadable"
			clue["commit_status"] = "unverified"
			out = append(out, clue)
			continue
		}
		path := target.root
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.IsDir() {
			clue["registration"] = "invalid_or_unreadable"
			clue["commit_status"] = "unverified"
			out = append(out, clue)
			continue
		}
		base, baseErr := CaptureProjectDeliveryBaseline(ctx, path)
		branch, branchErr := projectBaselineGit(ctx, path, "symbolic-ref", "HEAD")
		if baseErr == nil && base.Git && !base.Dirty && filepath.Clean(base.Root) == path &&
			branchErr == nil && strings.TrimSpace(string(branch)) == "refs/heads/"+found.Branch {
			clue["commit"] = base.Commit
		} else {
			clue["commit_status"] = "unverified"
		}
		out = append(out, clue)
	}
	return out, nil
}
