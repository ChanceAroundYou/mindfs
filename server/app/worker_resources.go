package app

import (
	"context"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

// The source is a live workflow on this service. Scope resolution only uses
// locally registered roots of the same account and the current owner index.
func (r *lifecycleAuthorityResolver) workerResourceTarget(ctx context.Context, source controlsync.ProjectRef, project string) (controlsync.ProjectRef, error) {
	var target controlsync.ProjectRef
	if r == nil || r.kanban == nil || r.kanban.Roots == nil || r.projects == nil || r.recheckPeerStatus(ctx, source) != nil {
		return target, actionclass.ErrOwnershipUnavailable
	}
	for _, root := range r.kanban.Roots.ListRoots() {
		candidate, ok, err := r.projects.Resolve(source.NodeID, root.ID)
		if err != nil {
			return target, err
		}
		if !ok || candidate.ProjectID != project {
			continue
		}
		if target.ProjectID != "" {
			return controlsync.ProjectRef{}, actionclass.ErrOwnershipUnavailable
		}
		target = candidate
	}
	if target.ProjectID == "" || r.recheckPeerStatus(ctx, target) != nil {
		return controlsync.ProjectRef{}, actionclass.ErrOwnershipUnavailable
	}
	return target, nil
}

func (r *lifecycleAuthorityResolver) workerResourceResolver(h *api.HTTPHandler) kanban.WorkerResourceResolver {
	return func(ctx context.Context, src controlsync.ProjectRef, id string) (controlsync.ProjectRef, error) {
		ref, err := r.workerResourceTarget(ctx, src, id)
		if err != nil {
			return ref, err
		}
		a := h.AppContext
		denied := actionclass.ErrOwnershipUnavailable
		if a == nil || a.Auth == nil || a.ProjectPilotControl == nil || a.ProjectPilotControl.Observe == nil || a.RuntimeUserID() == "" || a.RuntimeUserID() != r.kanban.ApprovalUser() {
			return ref, denied
		}
		user, err := a.Auth.Get(a.RuntimeUserID())
		if err != nil || user.Disabled {
			return ref, denied
		}
		for _, b := range []controlsync.ProjectRef{src, ref} {
			v, err := a.ProjectPilotControl.Observe(ctx, b.RootID)
			if err != nil || !v.Active || !v.Enabled || !v.Ready || v.Main.Ref != b {
				return ref, denied
			}
			mandate, ok, err := r.owners.WorkMandate(b.ProjectID, v.Main.OwnerID, string(actionclass.RoleRouter), "", "")
			if err != nil || ok && mandate.Revoked {
				return ref, denied
			}
			if src == ref {
				break
			}
		}
		return ref, nil
	}
}
