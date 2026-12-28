package api

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/kanban"
)

// Keep a bounded activity feed for this account. Only registered tool names
// and completion states cross into the public workspace. Never retain the
// arguments, return values, private transcript, or an adapter's error text.
type projectToolProgress struct {
	mu     sync.Mutex
	active map[projectToolActiveKey]bool
}
type projectToolActiveKey struct {
	root string
	id   uint64
}

type projectToolCall struct {
	ID     uint64 `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (p *projectToolProgress) instrument(turn *kanban.ProjectContextTurn, specs []kanban.RouterToolSpec, svc *kanban.Service) []kanban.RouterToolSpec {
	message, ok := strings.CutPrefix(turn.TurnID, "dialog:")
	if svc == nil || !ok || message == "" || turn.ContextKey != kanban.ProjectMainContextKey || turn.TaskID != "" {
		return specs
	}
	binding := kanban.ProjectContext{Ref: turn.Ref, RootID: turn.RootID, ProjectID: turn.ProjectID, OwnerID: turn.OwnerID, SessionKey: turn.SessionKey, ContextKey: turn.ContextKey}
	account := svc.ApprovalUser()
	out := append([]kanban.RouterToolSpec(nil), specs...)
	for i, spec := range specs {
		if spec.Handler == nil {
			continue
		}
		out[i].Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
			finish := turn.BeginReplyTool()
			defer finish()
			recordCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			id, recordErr := svc.StartProjectTool(recordCtx, binding, account, message, spec.Name)
			cancel()
			if recordErr == nil {
				p.mu.Lock()
				if p.active == nil {
					p.active = map[projectToolActiveKey]bool{}
				}
				p.active[projectToolActiveKey{binding.RootID, id}] = true
				p.mu.Unlock()
				defer func() { p.mu.Lock(); delete(p.active, projectToolActiveKey{binding.RootID, id}); p.mu.Unlock() }()
			}
			result, err := spec.Handler(ctx, args)
			if recordErr == nil {
				status := "complete"
				if err != nil {
					status = "failed"
				}
				recordCtx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
				_ = svc.FinishProjectTool(recordCtx, binding, account, message, id, status)
				cancel()
			}
			return result, err
		}
	}
	return out
}

func (p *projectToolProgress) snapshot(c kanban.ProjectContext, messages []kanban.WorkspaceExchange, svc *kanban.Service) map[string][]projectToolCall {
	if c.ContextKey != kanban.ProjectMainContextKey {
		return nil
	}
	ids := make(map[string]bool, len(messages))
	for _, msg := range messages {
		switch msg.State {
		case "consumed", "processed", "stopped", "failed":
			ids[msg.ID] = true
		}
	}
	result := map[string][]projectToolCall{}
	if svc == nil {
		return nil
	}
	var messageIDs []string
	for id := range ids {
		messageIDs = append(messageIDs, id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	p.mu.Lock()
	active := make([]uint64, 0, len(p.active))
	for key := range p.active {
		if key.root == c.RootID {
			active = append(active, key.id)
		}
	}
	p.mu.Unlock()
	records, err := svc.ProjectToolHistory(ctx, c, svc.ApprovalUser(), messageIDs, active)
	if err != nil {
		return result
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range records {
		status := r.Status
		if status == "running" && !p.active[projectToolActiveKey{c.RootID, r.ID}] {
			status = "unknown"
		}
		result[r.Message] = append(result[r.Message], projectToolCall{ID: r.ID, Name: r.Name, Status: status})
	}
	return result
}
