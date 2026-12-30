package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

func (m *workspaceManager) projectWorkspace(ws *api.AppContext, src *projectDialogReadGrantSource, observeOnly bool) func(context.Context, string) (api.ProjectWorkspace, error) {
	var workspace func(context.Context, string, bool) (api.ProjectWorkspace, error)
	workspace = func(ctx context.Context, id string, initialize bool) (api.ProjectWorkspace, error) {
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
		v.Effort = defaults.Normalized().Effort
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
				if v.Access.Active && !observeOnly {
					// Existing cards with ambiguous history remain outside project authority.
					if _, err = svc.BindUnambiguousLegacyTasks(ctx, main); err != nil {
						return v, err
					}
				}
				v.ProjectPlan, err = v.Store.ProjectPlan(ctx, main)
				if err != nil {
					return v, err
				}
				v.Token = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", v.Token, v.Access.Token, v.Version))))
				cfg := svc.ProjectRouterConfig(main.Ref).Normalized()
				v.Effort, v.FastService = cfg.Effort, cfg.FastService
				v.Token = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%q/%q/%q/%q", v.Token, cfg.Agent, cfg.Model, cfg.Effort, cfg.FastService))))
				v.Model = strings.TrimSpace(cfg.Agent + " " + cfg.Model)
				v.Enabled = true
				v.Active = v.Access.Active
				v.Ready = v.Access.AdapterReady
				v.ManagedTasks = make([]api.ProjectTaskSummary, 0)
				for _, task := range svc.ProjectDialogActionPilotStatuses(ctx, main) {
					if !task.Eligible {
						continue
					}
					v.ManagedTasks = append(v.ManagedTasks, api.ProjectTaskSummary{TaskID: task.TaskID})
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
		if !src.role.IsController() && m.shared.projectPrimaryLink != nil {
			return v, nil
		}
		if !initialize {
			return v, denied
		}
		if err := v.Access.Initialize(ctx); err != nil {
			return v, err
		}
		return workspace(ctx, id, false)
	}
	return func(ctx context.Context, id string) (api.ProjectWorkspace, error) {
		return workspace(ctx, id, !observeOnly)
	}
}
