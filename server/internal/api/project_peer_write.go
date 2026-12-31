package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
)

func peerCommandAllowed(a agentgw.ActionKind) bool {
	return a == agentgw.ActionProjectRouterStatus || a == agentgw.ActionProjectRouterCreate || a == agentgw.ActionProjectRouterSelect || a == agentgw.ActionProjectRouterEditDocument
}
func peerIntakeKey(parts ...string) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("peer:%x", sha256.Sum256(data))
}

// Use the target's workspace, approval service and durable task receipts.
// Never initialize an inactive project or renew a grant from a relay.
func (h *HTTPHandler) executeProjectPeerWrite(w http.ResponseWriter, r *http.Request, c *PilotControl, cmd projectPeerCommand, sourceCheck, accept func(context.Context) error) {
	ctx := r.Context()
	denied := func() { respondError(w, 409, errInvalidRequest("peer project unavailable or changed")) }
	write := cmd.Write
	if h.AppContext.Kanban == nil || write == nil || write.Action() != string(cmd.Action) {
		denied()
		return
	}
	check := func() error {
		if cmd.Action == agentgw.ActionProjectRouterEditDocument && !h.activePeerAccount(cmd.Account) {
			return fmt.Errorf("account no longer active")
		}
		if sourceCheck != nil {
			if err := sourceCheck(ctx); err != nil {
				return err
			}
		}
		if cmd.Action == agentgw.ActionProjectRouterEditDocument {
			_, err := h.observeLocalProjectPeer(ctx, c, cmd.Root, cmd.Ref)
			return err
		}
		return h.ProjectPeerStatusRecheck(ctx, cmd.Ref)
	}
	if cmd.Action == agentgw.ActionProjectRouterSelect {
		c.mu.Lock()
		defer c.mu.Unlock()
	}
	workspace := c.Workspace
	if cmd.Action == agentgw.ActionProjectRouterEditDocument {
		workspace = c.Observe
	}
	if workspace == nil {
		denied()
		return
	}
	v, err := workspace(ctx, cmd.Root)
	if err != nil || v.RootID != cmd.Root || v.Main.Ref != cmd.Ref || v.Main.ProjectID != cmd.Ref.ProjectID || !v.Ready || !v.Active || !v.Enabled || check() != nil {
		denied()
		return
	}
	switch cmd.Action {
	case agentgw.ActionProjectRouterEditDocument:
		if accept == nil || write.Document == nil {
			denied()
			return
		}
		receipt, err := h.AppContext.Kanban.ApplyPeerDocument(ctx, cmd.Ref, write.RequestID, *write.Document, func(context.Context) error { return check() }, accept)
		if err != nil {
			denied()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(receipt))
	case agentgw.ActionProjectRouterSelect:
		if h.selectWorkspaceRouter(ctx, c, v, write.Agent, write.Model, write.Effort, nil) != nil {
			denied()
			return
		}
		respondJSON(w, 200, map[string]string{"root_id": cmd.Root, "agent": write.Agent, "model": write.Model})
	case agentgw.ActionProjectRouterCreate:
		split := kanban.ProjectTaskSplit{MessageID: write.RequestID, Sequence: write.Sequence, Goal: write.Goal, CreateWorktree: write.Worktree}
		intake := c.projectTaskIntake(h.AppContext, write.Worktree)
		id, err := intake(kanban.WithProjectTaskSplit(ctx, split), v.Main, write.Name, write.Input, check)
		if id == "" {
			denied()
			return
		}
		respondJSON(w, 200, map[string]any{"task": map[string]string{"id": id, "root_id": cmd.Root}, "project_handoff_pending": err != nil, "started": false})
	default:
		denied()
	}
}
