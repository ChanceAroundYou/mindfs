package app

import (
	"context"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/session"
)

// SessionLink 是节点配置中的单向委托。只用于尚未纳入项目映射的普通对话。
// 不下发给模型，不从消息参数建立或扩展委托。
type SessionLink struct {
	FromNodeID  string    `json:"from_node_id,omitempty"`
	ToNodeID    string    `json:"to_node_id,omitempty"`
	UserID      string    `json:"user_id"`
	FromRoot    string    `json:"from_root"`
	FromSession string    `json:"from_session"`
	ToRoot      string    `json:"to_root"`
	ToSession   string    `json:"to_session"`
	ExpiresAt   time.Time `json:"expires_at,omitempty"`
}

type sessionLinkPolicy struct {
	links                        []SessionLink
	app                          *api.AppContext
	nodeID, nodeName, instanceID string
	projects                     *controlsync.ProjectMap
}

func (p *sessionLinkPolicy) allowed(ctx context.Context, req actionclass.Request) bool {
	a, t := req.Actor, req.Target
	if p == nil || p.app == nil || p.projects == nil || a.UserID == "" || p.app.RuntimeUserID() != a.UserID ||
		req.Action != actionclass.ActionSessionSend || !a.Resolved || a.Source != actionclass.SourceSessionChannel ||
		a.Role != actionclass.RoleChat || a.TaskID != "" || a.RunflowID != "" || a.RunflowNodeID != "" ||
		a.NodeID == "" || a.NodeID != p.nodeName || t.NodeID == "" || t.ProjectRef != (controlsync.ProjectRef{}) ||
		a.RootID == "" || t.RootID == "" || a.SessionKey == "" || t.SessionKey == "" ||
		t.TaskID != "" || t.State != actionclass.TargetActive || req.DecisionVersion != 0 {
		return false
	}
	for _, l := range p.links {
		if l.UserID != a.UserID || l.FromRoot != a.RootID || l.FromSession != a.SessionKey || l.ToRoot != t.RootID || l.ToSession != t.SessionKey ||
			(!l.ExpiresAt.IsZero() && !time.Now().Before(l.ExpiresAt)) {
			continue
		}
		if a.NodeID != t.NodeID {
			if l.remote(p.localID(), t.NodeID) && !p.mapped(t.NodeID, t.RootID) {
				return p.openChat(ctx, a.RootID, a.SessionKey)
			}
			continue
		}
		if l.FromNodeID == "" && l.ToNodeID == "" {
			return p.openChat(ctx, a.RootID, a.SessionKey) && p.openChat(ctx, t.RootID, t.SessionKey)
		}
	}
	return false
}

func (p *sessionLinkPolicy) localID() string {
	if p.instanceID != "" {
		return p.instanceID
	}
	return p.nodeID
}

func (l SessionLink) remote(from, to string) bool {
	return from != "" && to != "" && from != to && l.FromNodeID == from && l.ToNodeID == to && !l.ExpiresAt.IsZero() && time.Now().Before(l.ExpiresAt)
}

// accept is only called by the authenticated node transport. Recheck the recipient's
// own grant, mapping and open session immediately before enqueue.
func (p *sessionLinkPolicy) accept(ctx context.Context, from, fromRoot, fromKey, root, key string) bool {
	if p == nil || p.app == nil || p.projects == nil || p.app.RuntimeUserID() == "" || fromRoot == "" || fromKey == "" || p.mapped(from, fromRoot) {
		return false
	}
	for _, l := range p.links {
		if l.remote(from, p.localID()) && l.UserID == p.app.RuntimeUserID() && l.FromRoot == fromRoot && l.FromSession == fromKey && l.ToRoot == root && l.ToSession == key {
			return p.openChat(ctx, root, key)
		}
	}
	return false
}

func (p *sessionLinkPolicy) mapped(node, root string) bool {
	return node != "" && p.projects.HasProjectHistory(node, root)
}

func (p *sessionLinkPolicy) openChat(ctx context.Context, root, key string) bool {
	for _, node := range []string{p.nodeName, p.nodeID, p.instanceID} {
		if p.mapped(node, root) {
			return false
		}
	}
	mgr, err := p.app.GetSessionManager(root)
	if err != nil {
		return false
	}
	s, err := mgr.GetMeta(ctx, key)
	return err == nil && s != nil && s.Key == key && s.Type == session.TypeChat && s.TaskID == "" &&
		s.ParentSessionKey == "" && s.ArchivedAt == nil && s.ClosedAt == nil
}
