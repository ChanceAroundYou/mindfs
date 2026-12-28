package api

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
)

// Keep a bounded activity feed for this account. Only registered tool names
// and completion states cross into the public workspace. Never retain the
// arguments, return values, private transcript, or an adapter's error text.
type projectToolProgress struct {
	mu     sync.Mutex
	serial uint64
	recent []*projectToolEntry
}
type projectToolEntry struct {
	ref                                projectref.ProjectRef
	owner, root, project, key, message string
	call                               projectToolCall
}
type projectToolCall struct {
	ID     uint64 `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (p *projectToolProgress) instrument(turn *kanban.ProjectContextTurn, specs []kanban.RouterToolSpec) []kanban.RouterToolSpec {
	id, ok := strings.CutPrefix(turn.TurnID, "dialog:")
	if !ok || id == "" || turn.ContextKey != kanban.ProjectMainContextKey || turn.TaskID != "" {
		return specs
	}
	out := append([]kanban.RouterToolSpec(nil), specs...)
	for i, spec := range specs {
		if spec.Handler == nil {
			continue
		}
		out[i].Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
			finish := turn.BeginReplyTool()
			defer finish()
			entry := &projectToolEntry{ref: turn.Ref, owner: turn.OwnerID, root: turn.RootID, project: turn.ProjectID, key: turn.SessionKey, message: id}
			p.mu.Lock()
			p.serial++
			entry.call = projectToolCall{ID: p.serial, Name: spec.Name, Status: "running"}
			p.recent = append(p.recent, entry)
			if len(p.recent) > 512 {
				p.recent[0] = nil
				p.recent = p.recent[1:]
			}
			p.mu.Unlock()
			result, err := spec.Handler(ctx, args)
			p.mu.Lock()
			entry.call.Status = "complete"
			if err != nil {
				entry.call.Status = "failed"
			}
			p.mu.Unlock()
			return result, err
		}
	}
	return out
}

func (p *projectToolProgress) snapshot(c kanban.ProjectContext, messages []kanban.WorkspaceExchange) map[string][]projectToolCall {
	if c.ContextKey != kanban.ProjectMainContextKey {
		return nil
	}
	ids := make(map[string]bool, len(messages))
	for _, msg := range messages {
		switch msg.State {
		case "consumed", "processed", "stopped":
			ids[msg.ID] = true
		}
	}
	result := map[string][]projectToolCall{}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.recent {
		if ids[e.message] && e.ref == c.Ref && e.owner == c.OwnerID && e.root == c.RootID && e.project == c.ProjectID && e.key == c.SessionKey {
			result[e.message] = append(result[e.message], e.call)
		}
	}
	return result
}
