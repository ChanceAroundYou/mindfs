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
	return &api.PilotControl{Workspace: m.projectWorkspace(ws, src), Snapshot: func(ctx context.Context, p kanban.ProjectPilotPreflight) (api.PilotSnapshot, error) {
		var v api.PilotSnapshot
		unavailable := errors.New("project pilot binding unavailable")
		if !src.workspaceOwner(ws) {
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
		if p.BindingState == kanban.ProjectPilotBindingNone && state.Binding.TaskID == "" {
			return src.initialPilotSnapshot(ctx, ws, store, root, p)
		}
		if !p.MainSameGeneration || !pilotRootMatches(src.localNodeID, root, state.Binding.Ref) {
			return v, unavailable
		}
		main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
		if err != nil {
			return v, err
		}
		v, err = m.projectAccess(ctx, ws, src, store, main, root.RootPath)
		if err != nil {
			return v, err
		}
		encoded, err := json.Marshal([]any{ws.RuntimeUserID(), main, state.Binding, p.Generation, p.Owner, p.Phase, p.ExplicitPilot, p.PilotRevision, p.PilotExpired, p.PilotRenewable, v.Token})
		if err != nil {
			return v, err
		}
		v.Token = fmt.Sprintf("%x", sha256.Sum256(encoded))
		if p.ExplicitPilot && p.Pilot.Eligible && v.Active && v.AdapterReady && p.Owner == kanban.ProjectCutoverSideProject && !p.Frozen && ws.Kanban.ApprovalUser() == ws.RuntimeUserID() && ws.Kanban.ApprovalCreator() != nil {
			task, err := store.GetTask(ctx, p.TaskID)
			if err != nil {
				return v, err
			}
			if task.Status == kanban.StatusPending && task.ArchivedAt == "" {
				v.Propose = func(ctx context.Context, instruction string) error {
					task, err := store.GetTask(ctx, p.TaskID)
					if err != nil || task.Status != kanban.StatusPending || task.ArchivedAt != "" {
						return unavailable
					}
					// 同一试点内相同指令只投递一次，工作流仍须经原审批入口。
					body := fmt.Sprintf("请为当前任务 task_id=%s 提出工作流。只向 router_start_runflow 提交该任务，根据实际回执继续。任务要求如下。\n%s", p.TaskID, instruction)
					key := fmt.Sprintf("pilot-%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%s", p.TaskID, p.PilotRevision, instruction))))
					_, _, err = ws.Kanban.PostProjectDialogMessage(ctx, kanban.ProjectDialogMessageInput{
						RootID: p.RootID, Ref: main.Ref, OwnerID: main.OwnerID, ContextKey: main.ContextKey, Body: body,
						Origin: kanban.ProjectDialogOriginUser, Source: "pilot", Timeline: "task-" + p.TaskID, ClientMessageID: key,
					})
					return err
				}
			}
		}
		return v, nil
	}}
}

func (m *workspaceManager) projectAccess(ctx context.Context, ws *api.AppContext, src *projectDialogReadGrantSource, store *kanban.TaskStore, main kanban.ProjectContext, path string) (api.PilotSnapshot, error) {
	var v api.PilotSnapshot
	unavailable := errors.New("project binding unavailable")
	cfg := ws.Kanban.ProjectRouterConfig(main.Ref)
	req := kanban.ProjectDialogReadGrantRequest{RootID: main.RootID, RootPath: path, ProjectID: main.ProjectID, ContextKey: main.ContextKey, OwnerID: main.OwnerID, Ref: main.Ref, Adapter: cfg.Agent}
	if err := src.checkTrustedFacts(ctx, req); err != nil {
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
	if !found {
		v.ReadReason = "read mandate missing"
	} else {
		ownerAccess := src.workspaceProjectOwner(req)
		if !ownerAccess {
			v.ReadExpiresAt = mandate.ExpiresAt
		}
		switch {
		case mandate.Revoked:
			v.ReadReason = "read mandate revoked"
		case !ownerAccess && mandate.DecisionVersion != version:
			v.ReadReason = "read mandate decision version changed"
		case len(mandate.Scopes) != 1 || mandate.Scopes[0] != controlsync.ProjectReadMandateScope:
			v.ReadReason = "read mandate scope changed"
		case !ownerAccess && !mandate.ExpiresAt.IsZero() && !time.Now().UTC().Before(mandate.ExpiresAt):
			v.ReadReason = "read mandate expired"
		}
		v.ReadRenewable = !ownerAccess && !mandate.Revoked && !mandate.ExpiresAt.IsZero() && !time.Now().UTC().Before(mandate.ExpiresAt) && mandate.DecisionVersion == version && len(mandate.Scopes) == 1 && mandate.Scopes[0] == controlsync.ProjectReadMandateScope
	}
	// Preflight never creates SDK directories or starts a provider.
	if src.capability.test {
		_, err = src.resolveCapability(ctx, req)
		v.AdapterReady = err == nil
	} else if cfg.Agent == "claude" {
		v.AdapterReady = api.CheckProjectClaudeAdapter(ws.Agents, cfg.Agent) == nil
	} else if cfg.Agent == "codex" {
		v.AdapterReady = api.CheckProjectCodexAdapter(ws.Agents, cfg.Agent) == nil
	}
	_, _, _, err = src.resolveMandate(ctx, req)
	v.Active = err == nil
	if v.Active {
		v.ReadReason = ""
	} else if v.ReadReason == "" {
		v.ReadReason = err.Error()
	}

	raw, err := json.Marshal([]any{ws.RuntimeUserID(), main, cfg.Agent, cfg.Model, version, mandate})
	if err != nil {
		return v, err
	}
	v.Token = fmt.Sprintf("%x", sha256.Sum256(raw))
	v.IssueRead = func(ctx context.Context) error {
		if _, err := src.resolveCapability(ctx, req); err != nil {
			return err
		}
		if !src.workspaceOwner(ws) {
			return unavailable
		}
		if !src.role.IsController() && !src.nodeWorkspaceRead(main.Ref) {
			return unavailable
		}
		if err := src.checkTrustedFacts(ctx, req); err != nil {
			return err
		}
		in := ProjectReadMandateInput{
			Ref: main.Ref, ActorID: main.OwnerID, Action: ProjectReadMandateIssue,
			ExpectedGeneration: mandate.Generation + 1, ownerBound: true,
		}
		_, err := m.applyBoundProjectRead(ctx, ws, in, src.projects, src.owners)
		return err
	}

	return v, nil
}
