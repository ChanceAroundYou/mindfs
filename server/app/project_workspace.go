package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

func (m *workspaceManager) projectWorkspace(ws *api.AppContext, src *projectDialogReadGrantSource) func(context.Context, string) (api.ProjectWorkspace, error) {
	return func(ctx context.Context, id string) (api.ProjectWorkspace, error) {
		v := api.ProjectWorkspace{RootID: id, State: "disabled"}
		denied := errors.New("local project unavailable")
		node, _ := m.NodeIdentity()
		if !src.workspaceOwner(ws) {
			return v, denied
		}
		root, ok := ws.Dirs.Get(id)
		if !ok || root.CreatedAt.IsZero() {
			return v, denied
		}
		instance := pilotRootInstance(node, root)
		ref, mapped, err := src.projects.Resolve(node, id)
		if err != nil || !mapped && src.projects.HasProjectHistory(node, id) || mapped && !pilotRootMatches(node, root, ref) {
			return v, denied
		}
		v.Token = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("workspace/%s/%s/%v", ws.RuntimeUserID(), instance, ref))))
		svc := ws.Kanban
		defaults := svc.RouterConfig()
		v.Model = strings.TrimSpace(defaults.Agent + " " + defaults.Model)
		if mapped {
			main, found, err := svc.ResolveProjectContext(ctx, id, ref.ProjectID, kanban.ProjectMainContextKey)
			if err != nil || found && (main.Ref != ref || main.TaskID != "") {
				return v, denied
			}
			if found {
				v.Store, err = svc.TaskStoreForRoot(id)
				if err != nil {
					return v, err
				}
				v.Main = main
				v.ProjectID = main.ProjectID
				v.Access, err = m.projectAccess(ctx, ws, src, v.Store, main, root.RootPath)
				if err != nil {
					return v, err
				}
				v.ProjectPlan, err = v.Store.ProjectPlan(ctx, main)
				if err != nil {
					return v, err
				}
				v.Token = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", v.Token, v.Access.Token, v.Version))))
				cfg := svc.ProjectRouterConfig(main.Ref)
				v.Model = strings.TrimSpace(cfg.Agent + " " + cfg.Model)
				mode := cfg.ModeForRoot(id)
				v.Enabled = true
				v.Active = v.Access.Active
				v.Revoked = v.Access.Revoked
				v.Revocable = v.Access.Revocable
				v.UseRouter = true
				v.Ready = v.Access.AdapterReady && (mode == kanban.RouterModeRoute || mode == kanban.RouterModeCoordinate)
				v.Busy = svc.ProjectPilotOccupied(id)
				if p := svc.ProjectDialogActionPilotStatus(ctx, main); p.Eligible {
					v.Pilot = p.TaskID
				}
				v.State = "idle"
				for _, d := range svc.ProjectDialogSupervisorStatus() {
					if d.RootID == id && d.ProjectID == main.ProjectID && d.RootInstance == main.RootInstance && d.Revision == main.Revision && d.ContextKey == main.ContextKey {
						v.State = d.State
					}
				}
				if !v.Active {
					v.State = "unauthorized"
				}
				if !v.Ready {
					v.State = "unavailable"
				}
				return v, nil
			}
		}
		if !mapped && m.hasWorkspaceSessionLink(ws.RuntimeUserID(), id) {
			v.LinkConflict = true
			return v, nil
		}
		v.Access.Initialize = func(ctx context.Context) error {
			now, ok := ws.Dirs.Get(id)
			if !ok || pilotRootInstance(node, now) != instance {
				return denied
			}
			target := ref
			if !mapped {
				var err error
				target, err = src.projects.RegisterRoot(controlsync.RootObservation{NodeID: node, RootID: id, RootInstance: instance, Name: root.Name})
				if err != nil {
					return err
				}
			}
			_, err := svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: id, Ref: target, ContextKey: kanban.ProjectMainContextKey})
			return err
		}
		return v, nil
	}
}

// Mapping a root disables legacy session links. Never do this implicitly.
func (m *workspaceManager) hasWorkspaceSessionLink(user, root string) bool {
	node, _ := m.NodeIdentity()
	if m.shared.relayInstanceID != "" {
		node = m.shared.relayInstanceID
	}
	for _, link := range m.shared.sessionLinks {
		if link.UserID != user || (!link.ExpiresAt.IsZero() && !time.Now().Before(link.ExpiresAt)) {
			continue
		}
		if link.FromRoot == root && (link.FromNodeID == "" || link.FromNodeID == node) ||
			link.ToRoot == root && (link.ToNodeID == "" || link.ToNodeID == node) {
			return true
		}
	}
	return false
}
