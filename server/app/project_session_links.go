package app

import (
	"context"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

// ProjectBound returns true when a link is pinned to at least one registered root.
// Never infer a grant from the presence of a project or from a matching display name.
func (l SessionLink) ProjectBound() bool {
	return l.FromProject != (controlsync.ProjectRef{}) || l.ToProject != (controlsync.ProjectRef{})
}

// ValidProjectLink checks the configuration shape. Runtime checks are repeated on
// the node hosting each chat and require the exact registered root instance.
func (l SessionLink) ValidProjectLink() bool {
	if !l.ProjectBound() || l.ExpiresAt.IsZero() || l.UserID == "" || l.FromSession == "" || l.ToSession == "" ||
		l.FromRoot == "" || l.ToRoot == "" || (l.FromNodeID == "") != (l.ToNodeID == "") ||
		(l.FromNodeID != "" && l.FromNodeID == l.ToNodeID) {
		return false
	}
	return refMatchesEndpoint(l.FromProject, l.FromNodeID, l.FromRoot) && refMatchesEndpoint(l.ToProject, l.ToNodeID, l.ToRoot)
}

func refMatchesEndpoint(ref controlsync.ProjectRef, node, root string) bool {
	return ref == (controlsync.ProjectRef{}) || (ref.NodeID != "" && (node == "" || ref.NodeID == node) &&
		ref.RootID == root && ref.ProjectID != "" && ref.RootInstance != "" && ref.Revision > 0)
}

func (l SessionLink) binding() api.SessionLinkBinding {
	return api.SessionLinkBinding{From: l.FromProject, To: l.ToProject}
}

// The peer validates its own filesystem and live project map. If this node
// also has a record of that peer, a stale or unbound record must fail closed.
func (p *sessionLinkPolicy) peerMatches(node, root string, ref controlsync.ProjectRef) bool {
	if !p.mapped(node, root) {
		return true
	}
	return ref.NodeID == node && ref.RootID == root && p.projects.VerifyRef(ref) == nil
}

func (p *sessionLinkPolicy) localMatches(ctx context.Context, root string, ref controlsync.ProjectRef) bool {
	if ref == (controlsync.ProjectRef{}) {
		for _, node := range []string{p.nodeName, p.nodeID, p.instanceID} {
			if p.mapped(node, root) {
				return false
			}
		}
		return true
	}
	if ref.RootID != root || ref.NodeID != p.localID() || p.projects.VerifyRef(ref) != nil || p.app.Kanban == nil {
		return false
	}
	info, err := p.app.GetRoot(root)
	if err != nil || !pilotRootMatches(ref.NodeID, info, ref) {
		return false
	}
	store, err := p.app.Kanban.TaskStoreForRoot(root)
	if err != nil {
		return false
	}
	own := kanban.NewProjectOwnership(store, ref.NodeID, nil)
	stops, err := own.ListProjectStops(ctx, ref)
	if err != nil {
		return false
	}
	for _, s := range stops {
		if s.Confirmed {
			return false
		}
	}
	return true
}

func (l SessionLink) matches(user, fromRoot, fromKey, toRoot, toKey string) bool {
	return l.UserID == user && l.FromRoot == fromRoot && l.FromSession == fromKey && l.ToRoot == toRoot && l.ToSession == toKey &&
		(!l.ProjectBound() || l.ValidProjectLink()) && (l.ExpiresAt.IsZero() || time.Now().Before(l.ExpiresAt))
}
