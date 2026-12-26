package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

// The HTTP handler always rebuilds this snapshot before a mutation. Neither the
// actor nor the project reference comes from the browser.
func (m *workspaceManager) pilotControl(ws *api.AppContext, src *projectDialogReadGrantSource) *api.PilotControl {
	return &api.PilotControl{Snapshot: func(ctx context.Context, p kanban.ProjectPilotPreflight) (api.PilotSnapshot, error) {
		var v api.PilotSnapshot
		unavailable := errors.New("project pilot binding unavailable")
		if !m.Role().IsController() || ws.RuntimeUserID() == "" || ws.RuntimeUserID() != m.PrimaryUserID() || src.owners == nil || src.projects == nil || !p.MainSameGeneration {
			return v, unavailable
		}
		root, ok := ws.Dirs.Get(p.RootID)
		if !ok {
			return v, unavailable
		}
		store, err := ws.Kanban.TaskStoreForRoot(p.RootID)
		if err != nil {
			return v, err
		}
		state, err := store.ProjectCutover().ResolveTask(ctx, p.RootID, p.TaskID)
		if err != nil || state.Generation != p.Generation || state.Owner != p.Owner || state.Phase != p.Phase {
			return v, unavailable
		}
		main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
		if err != nil {
			return v, err
		}
		cfg := ws.Kanban.RouterConfig()
		req := kanban.ProjectDialogReadGrantRequest{RootID: p.RootID, RootPath: root.RootPath, ProjectID: main.ProjectID, ContextKey: main.ContextKey, OwnerID: main.OwnerID, Ref: main.Ref, Adapter: cfg.Agent}
		if err = src.checkTrustedFacts(ctx, req); err != nil {
			return v, err
		}
		owner, ok, err := src.owners.Owner(main.ProjectID)
		if err != nil || !ok || owner.OwnerID != main.OwnerID || owner.RootInstance != main.Ref.RootInstance || owner.Revision != main.Ref.Revision || owner.NodeID != main.Ref.NodeID || owner.RootID != main.Ref.RootID {
			return v, unavailable
		}
		version, err := kanban.NewProjectOwnership(store, main.Ref.NodeID, src.link).ProjectDecisionVersion(ctx, main.ProjectID)
		if err != nil {
			return v, err
		}
		mandate, found, err := src.owners.WorkMandate(main.ProjectID, main.OwnerID, controlsync.ProjectReadMandateRole, "", "")
		if err != nil {
			return v, err
		}
		v.Generation = mandate.Generation
		// Preflight never creates SDK directories or starts a provider.
		if src.capability.test {
			_, err = src.resolveCapability(ctx, req)
			v.AdapterReady = err == nil
		} else if cfg.Agent == "claude" {
			v.AdapterReady = api.CheckProjectClaudeAdapter(ws.Agents, cfg.Agent) == nil
		} else if cfg.Agent == "codex" {
			v.AdapterReady = api.CheckProjectCodexAdapter(ws.Agents, cfg.Agent) == nil
		}
		if found {
			_, _, _, err = src.resolveMandate(ctx, req)
			v.Active = err == nil
		}
		encoded, err := json.Marshal([]any{ws.RuntimeUserID(), main, state.Binding, p.Generation, p.Owner, p.Phase, p.ExplicitPilot, p.PilotRevision, cfg.Agent, cfg.Model, version, mandate})
		if err != nil {
			return v, err
		}
		v.Token = fmt.Sprintf("%x", sha256.Sum256(encoded))
		v.ChangeRead = func(ctx context.Context, issue bool) error {
			in := ProjectReadMandateInput{Ref: main.Ref, ActorID: main.OwnerID, ExpectedGeneration: mandate.Generation, Action: ProjectReadMandateRevoke}
			if issue {
				if _, err := src.resolveCapability(ctx, req); err != nil {
					return err
				}
				in.Action = ProjectReadMandateIssue
				in.ExpectedGeneration++
				in.ExpiresAt = time.Now().UTC().Add(time.Hour)
			}
			_, err := m.ApplyProjectReadMandate(ctx, ws, in)
			return err
		}
		return v, nil
	}}
}
