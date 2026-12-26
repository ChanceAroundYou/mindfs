package app

import (
	"context"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/session"
)

// SessionLink 仅用于兼容旧配置。普通聊天的发信资格按当前账户和会话状态确定。
type SessionLink struct {
	FromProject controlsync.ProjectRef `json:"from_project,omitempty"`
	ToProject   controlsync.ProjectRef `json:"to_project,omitempty"`
	FromNodeID  string                 `json:"from_node_id,omitempty"`
	ToNodeID    string                 `json:"to_node_id,omitempty"`
	UserID      string                 `json:"user_id"`
	FromRoot    string                 `json:"from_root"`
	FromSession string                 `json:"from_session"`
	ToRoot      string                 `json:"to_root"`
	ToSession   string                 `json:"to_session"`
	ExpiresAt   time.Time              `json:"expires_at,omitempty"`
}

type sessionLinkPolicy struct {
	app                          *api.AppContext
	nodeID, nodeName, instanceID string
	projects                     *controlsync.ProjectMap
}

func (p *sessionLinkPolicy) allowed(ctx context.Context, req actionclass.Request) bool {
	_, ok := p.outgoing(ctx, req)
	return ok
}

func (p *sessionLinkPolicy) outgoing(ctx context.Context, req actionclass.Request) (api.SessionLinkBinding, bool) {
	a, t := req.Actor, req.Target
	if p == nil || p.app == nil || p.projects == nil || a.UserID == "" || p.app.RuntimeUserID() != a.UserID ||
		req.Action != actionclass.ActionSessionSend || !a.Resolved || a.Source != actionclass.SourceSessionChannel ||
		a.Role != actionclass.RoleChat || a.TaskID != "" || a.RunflowID != "" || a.RunflowNodeID != "" ||
		a.NodeID == "" || a.NodeID != p.nodeName || t.NodeID == "" ||
		a.RootID == "" || t.RootID == "" || a.SessionKey == "" || t.SessionKey == "" ||
		t.TaskID != "" || t.State != actionclass.TargetActive || req.DecisionVersion != 0 {
		return api.SessionLinkBinding{}, false
	}
	from, ok := p.currentRef(p.localID(), a.RootID)
	if !ok || !p.openChat(ctx, a.RootID, a.SessionKey, from) {
		return api.SessionLinkBinding{}, false
	}
	local := a.NodeID == t.NodeID
	node := t.NodeID
	if local {
		node = p.localID()
	} else if node == p.localID() || p.localID() == "" {
		return api.SessionLinkBinding{}, false
	}
	to, ok := p.currentRef(node, t.RootID)
	if !ok || (t.ProjectRef != (controlsync.ProjectRef{}) && t.ProjectRef != to) ||
		(local && !p.openChat(ctx, t.RootID, t.SessionKey, to)) {
		return api.SessionLinkBinding{}, false
	}
	return api.SessionLinkBinding{UserID: a.UserID, From: from, To: to}, true
}

func (p *sessionLinkPolicy) localID() string {
	if p.instanceID != "" {
		return p.instanceID
	}
	return p.nodeID
}

// A remote node may not have our project map. Resolve the destination here
// and verify any revision already known to the authenticated sender.
func (p *sessionLinkPolicy) accept(ctx context.Context, from, fromRoot, fromKey, root, key string, binding api.SessionLinkBinding) bool {
	if p == nil || p.app == nil || p.projects == nil || binding.UserID == "" || binding.UserID != p.app.RuntimeUserID() ||
		from == "" || from == p.localID() || fromRoot == "" || fromKey == "" || root == "" || key == "" ||
		!p.peerMatches(from, fromRoot, binding.From) {
		return false
	}
	to, ok := p.currentRef(p.localID(), root)
	return ok && (binding.To == (controlsync.ProjectRef{}) || binding.To == to) && p.openChat(ctx, root, key, to)
}

func (p *sessionLinkPolicy) currentRef(node, root string) (controlsync.ProjectRef, bool) {
	// Project Router registers with the local node ID. On workers the
	// controller can use a separate relay instance ID for transport.
	if node == p.localID() && node != p.nodeID && p.mapped(p.nodeID, root) {
		node = p.nodeID
	}
	ref, active, err := p.projects.Resolve(node, root)
	return ref, err == nil && (active || !p.mapped(node, root))
}

func (p *sessionLinkPolicy) mapped(node, root string) bool {
	return node != "" && p.projects.HasProjectHistory(node, root)
}

func (p *sessionLinkPolicy) openChat(ctx context.Context, root, key string, ref controlsync.ProjectRef) bool {
	if !p.localMatches(ctx, root, ref) {
		return false
	}
	mgr, err := p.app.GetSessionManager(root)
	if err != nil {
		return false
	}
	s, err := mgr.GetMeta(ctx, key)
	return err == nil && s != nil && s.Key == key && s.Type == session.TypeChat && s.TaskID == "" &&
		s.ParentSessionKey == "" && s.ArchivedAt == nil && s.ClosedAt == nil
}
