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
	a, t, p := req.Actor, req.Target, r.sessionLinks
	var none controlsync.ProjectRef
	if p == nil || p.app == nil || p.projects == nil || r.owners == nil ||
		req.Action != actionclass.ActionProjectRouterStatus || req.DecisionVersion != 0 ||
		!a.Resolved || a.Source != actionclass.SourceSessionChannel || a.Role != actionclass.RoleChat ||
		a.UserID == "" || a.UserID != p.app.RuntimeUserID() || a.NodeID != p.nodeName || a.RootID == "" ||
		a.SessionKey == "" || a.TaskID != "" || a.RunflowID != "" || a.RunflowNodeID != "" ||
		t.RootID == "" || t.NodeID == "" || t.SessionKey != a.SessionKey || t.TaskID != "" || t.State != actionclass.TargetActive {
		return none, false
	}
	from, ok := p.currentRef(p.localID(), a.RootID)
	if !ok || !p.openChat(ctx, a.RootID, a.SessionKey, from) {
		return none, false
	}
	local := t.NodeID == p.localID() || t.NodeID == p.nodeID
	if local && a.RootID != t.RootID || !local && r.controllerID == "" {
		return none, false
	}
	ref, ok := p.currentRef(t.NodeID, t.RootID)
	if !ok || t.ProjectRef != none && t.ProjectRef != ref {
		return none, false
	}
	for _, binding := range []controlsync.ProjectRef{from, ref} {
		if binding.ProjectID == "" {
			continue
		}
		m, found, err := r.owners.WorkMandate(binding.ProjectID, a.UserID, string(a.Role), "", a.SessionKey)
		if err != nil || found && m.Revoked {
			return none, false
		}
	}
	if local && (ref.ProjectID == "" || r.recheckPeerStatus(ctx, ref) != nil) {
		return none, false
	}
	return ref, true
}
