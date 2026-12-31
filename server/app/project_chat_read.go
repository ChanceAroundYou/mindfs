package app

import (
	"context"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/controlsync"
)

// chatProjectRead is exclusively for the fixed read views of a managed ordinary
// session. A remote mapping can be absent here. The peer checks its own active
// binding, owner, decision version and stops before returning any data.
func (r *lifecycleAuthorityResolver) chatProjectRead(ctx context.Context, req actionclass.Request) (controlsync.ProjectRef, bool) {
	if req.Action != actionclass.ActionProjectRouterStatus || req.Target.TaskID != "" {
		return controlsync.ProjectRef{}, false
	}
	return r.chatProjectAccess(ctx, req)
}

// Only the fixed task-message POST uses this check. Deleting a message has
// the same action name in the generic policy and must never inherit it.
func (r *lifecycleAuthorityResolver) chatProjectMessage(ctx context.Context, req actionclass.Request) (controlsync.ProjectRef, bool) {
	if req.Action != actionclass.ActionTaskMessage || req.Target.TaskID == "" || req.WorkerReport {
		return controlsync.ProjectRef{}, false
	}
	return r.chatProjectAccess(ctx, req)
}

func (r *lifecycleAuthorityResolver) chatProjectAccess(ctx context.Context, req actionclass.Request) (controlsync.ProjectRef, bool) {
	a, t, p := req.Actor, req.Target, r.sessionLinks
	var none controlsync.ProjectRef
	if p == nil || p.app == nil || p.projects == nil || r.owners == nil ||
		req.DecisionVersion != 0 ||
		!a.Resolved || a.Source != actionclass.SourceSessionChannel || a.Role != actionclass.RoleChat ||
		a.UserID == "" || a.UserID != p.app.RuntimeUserID() || a.NodeID != p.nodeName || a.RootID == "" ||
		a.SessionKey == "" || a.TaskID != "" || a.RunflowID != "" || a.RunflowNodeID != "" ||
		t.RootID == "" || t.NodeID == "" || t.SessionKey != a.SessionKey || t.State != actionclass.TargetActive {
		return none, false
	}
	from, ok := p.currentRef(p.localID(), a.RootID)
	if !ok || !p.openChat(ctx, a.RootID, a.SessionKey, from) {
		return none, false
	}
	local := t.NodeID == p.localID() || t.NodeID == p.nodeID
	if local && t.TaskID == "" && a.RootID != t.RootID || !local && r.controllerID == "" {
		return none, false
	}
	ref, ok := p.currentRef(t.NodeID, t.RootID)
	if !ok || t.ProjectRef != none && t.ProjectRef != ref {
		return none, false
	}
	if !r.chatNotRevoked(from, a.UserID, a.SessionKey, "") || !r.chatNotRevoked(ref, a.UserID, a.SessionKey, t.TaskID) {
		return none, false
	}
	if local && (ref.ProjectID == "" || r.recheckPeerStatus(ctx, ref) != nil) {
		return none, false
	}
	return ref, true
}

// An absent grant is normal. Explicit revocation still applies on either side.
func (r *lifecycleAuthorityResolver) chatNotRevoked(ref controlsync.ProjectRef, account, session, task string) bool {
	if ref.ProjectID == "" {
		return true
	}
	if r.owners == nil {
		return false
	}
	for _, id := range []string{"", task} {
		m, found, err := r.owners.WorkMandate(ref.ProjectID, account, string(actionclass.RoleChat), id, session)
		if err != nil || found && m.Revoked {
			return false
		}
		if task == "" {
			break
		}
	}
	return true
}
