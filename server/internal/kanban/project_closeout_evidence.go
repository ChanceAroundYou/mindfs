package kanban

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// validateProjectAcceptanceEvidence checks proposed evidence without writing it.
// File evidence must be a regular file bound to the correct worktree;
// path resolution and symlink checks are shared with completion evaluation.
func validateProjectAcceptanceEvidence(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, items []AcceptanceItemInput) error {
	if store == nil {
		return fmt.Errorf("project closeout: task store required")
	}
	var rows []RunflowNode
	if run != nil {
		var err error
		rows, err = store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return fmt.Errorf("project closeout: read nodes: %w", err)
		}
	}
	nonfile := false
	for i, item := range items {
		if item.EvidenceClass == AcceptanceIndependentVerification {
			nonfile = true
			if !projectNonfileReviewed(ctx, svc, store, task, run, item.NodeID, item.EvidenceRef) {
				return fmt.Errorf("project closeout: acceptance item %d: non-file evidence unavailable", i+1)
			}
			continue
		}
		if item.EvidenceClass != AcceptanceArtifact {
			return fmt.Errorf("project closeout: acceptance item %d requires artifact evidence", i+1)
		}
		if item.NodeID != "" {
			node, ok := completionNodeEvidenceRun(rows, item.NodeID)
			if !ok {
				return fmt.Errorf("project closeout: acceptance item %d: unknown node %q", i+1, item.NodeID)
			}
			if path := strings.TrimSpace(node.WorktreePath); path != "" {
				info, err := os.Lstat(path)
				if err != nil || !info.IsDir() {
					return fmt.Errorf("project closeout: acceptance item %d: node worktree unavailable: %s", i+1, path)
				}
			}
		}
		if path := strings.TrimSpace(task.WorktreePath); path != "" && (task.WorktreeMissing || !projectEvidenceDirectory(path)) {
			return fmt.Errorf("project closeout: acceptance item %d: task worktree unavailable: %s", i+1, path)
		}
		roots, err := completionWorkspaceRoots(ctx, svc, store, task, rows, nil, item.NodeID)
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: %w", i+1, err)
		}
		// Never let an unrelated sibling worktree satisfy a node's evidence. When
		// no node worktree is declared, retain the selected task or project root.
		allowed := []completionRoot{{path: roots.primary, label: roots.source}}
		if item.NodeID == "" {
			for _, root := range roots.allowed {
				if root.label == "项目根" {
					allowed = append(allowed, root)
				}
			}
		}
		roots.allowed = allowed
		full, _, err := completionResolveEvidence(roots, item.EvidenceRef, item.NodeID)
		if err == nil {
			err = completionGuardSymlinkEscape(roots, full, item.EvidenceRef)
		}
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: %w", i+1, err)
		}
		info, err := os.Lstat(full)
		if err != nil {
			return fmt.Errorf("project closeout: acceptance item %d: cannot inspect artifact %q: %w", i+1, item.EvidenceRef, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("project closeout: acceptance item %d: artifact %q is not a regular file", i+1, item.EvidenceRef)
		}
	}
	if nonfile {
		for _, item := range items {
			if item.EvidenceClass != AcceptanceIndependentVerification {
				return fmt.Errorf("project closeout: non-file scope excludes file delivery")
			}
		}
	}
	return nil
}

func projectEvidenceDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}
