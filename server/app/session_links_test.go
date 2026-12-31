package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

func TestLocalSessionSendGrant(t *testing.T) {
	ctx := t.Context()
	parent := t.TempDir()
	dirs := fs.NewRegistry(filepath.Join(parent, "roots.json"))
	appCtx := &api.AppContext{Dirs: dirs}
	appCtx.Kanban = mindfs.NewService(appCtx)
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "worker1"}, "acct")
	chat := func(root string) string {
		p := filepath.Join(parent, root)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := dirs.Upsert(p); err != nil {
			t.Fatal(err)
		}
		mgr, err := appCtx.GetSessionManager(root)
		if err != nil {
			t.Fatal(err)
		}
		cur, err := mgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		return cur.Key
	}
	a, b := chat("source"), chat("receiver")
	projects, err := controlsync.NewProjectMapAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owners, err := controlsync.NewProjectOwnerIndexAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shared := sharedServices{projectMap: projects, projectOwnerIndex: owners}
	makeHandler := func() *api.HTTPHandler {
		h := &api.HTTPHandler{AppContext: appCtx, NodeRole: nodeinfo.RoleWorker, NodeID: "node-id", NodeName: "worker1"}
		wireLifecycleAuthority(h, shared, appCtx.Kanban)
		return h
	}
	req := actionclass.Request{
		Actor:  actionclass.ManagedActor{Role: actionclass.RoleChat, Resolved: true, Source: actionclass.SourceSessionChannel, NodeID: "worker1", RootID: "source", UserID: "acct", SessionKey: a},
		Target: actionclass.Target{NodeID: "worker1", RootID: "receiver", SessionKey: b, State: actionclass.TargetActive}, Action: actionclass.ActionSessionSend,
	}
	h := makeHandler()
	d := h.LocalAgentAuthority.Authorize(ctx, req)
	if !d.Allowed || len(d.Scopes) != 1 || d.Scopes[0] != "session.send:"+b {
		t.Fatalf("default send on worker: %+v", d)
	}
	if err := h.TargetExecutionRecheck(ctx, req); err != nil {
		t.Fatal(err)
	}

	deny := func(q actionclass.Request) {
		t.Helper()
		if d := h.LocalAgentAuthority.Authorize(ctx, q); d.Allowed {
			t.Fatalf("unexpected grant %+v", q)
		}
	}
	reverse := req
	reverse.Actor.RootID, reverse.Actor.SessionKey = "receiver", b
	reverse.Target.RootID, reverse.Target.SessionKey = "source", a
	if d := h.LocalAgentAuthority.Authorize(ctx, reverse); !d.Allowed {
		t.Fatal("reverse delivery needs no link", d)
	}
	for _, change := range []func(*actionclass.Request){
		func(q *actionclass.Request) { q.Actor.Role = actionclass.RoleWorker; q.Actor.TaskID = "task" },
		func(q *actionclass.Request) { q.Actor.UserID = "other" },
		func(q *actionclass.Request) { q.Actor.SessionKey = "other" },
		func(q *actionclass.Request) { q.Actor.Source = actionclass.SourceManagedToken },
		func(q *actionclass.Request) { q.Target.SessionKey = "other" },
		func(q *actionclass.Request) { q.Target.TaskID = "task" },
		func(q *actionclass.Request) { q.Action = actionclass.ActionSessionCompact },
	} {
		q := req
		change(&q)
		deny(q)
	}
	peer := chat("source")
	same := req
	same.Target.RootID, same.Target.SessionKey = "source", peer
	if d := h.LocalAgentAuthority.Authorize(ctx, same); !d.Allowed {
		t.Errorf("default same-root send denied: %+v", d)
	}
	sourceMgr, err := appCtx.GetSessionManager("source")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sourceMgr.SetArchived(ctx, peer, true); err != nil {
		t.Fatal(err)
	}
	if err = h.TargetExecutionRecheck(ctx, same); err == nil {
		t.Error("same-root destination archived during delivery passed recheck")
	}
	q := req
	q.Target.NodeID = "peer-id"
	if d := h.LocalAgentAuthority.Authorize(ctx, q); !d.Allowed {
		t.Fatalf("cross-node send: %+v", d)
	}
	controller := &api.HTTPHandler{AppContext: appCtx, NodeRole: nodeinfo.RoleController, NodeID: "node-id", NodeName: "worker1"}
	wireLifecycleAuthority(controller, shared, appCtx.Kanban)
	read := q
	read.Action = actionclass.ActionProjectRouterStatus
	read.Target.SessionKey = a
	if _, ok := controller.ChatProjectRead(ctx, read); !ok {
		t.Fatal("controller chat cannot request target-local verification")
	}
	for _, change := range []func(*actionclass.Request){
		func(r *actionclass.Request) { r.Actor.UserID = "other" },
		func(r *actionclass.Request) { r.Actor.Source = actionclass.SourceManagedToken },
		func(r *actionclass.Request) { r.Actor.TaskID = "worker" },
		func(r *actionclass.Request) { r.Action = actionclass.ActionProjectRouterCreate },
		func(r *actionclass.Request) { r.Actor.SessionKey = peer; r.Target.SessionKey = peer },
		func(r *actionclass.Request) { r.Target.NodeID = "node-id" },
	} {
		altered := read
		change(&altered)
		if _, ok := controller.ChatProjectRead(ctx, altered); ok {
			t.Errorf("invalid chat read %+v", altered)
		}
	}
	message := read
	message.Action = actionclass.ActionTaskMessage
	message.Target.TaskID = "task_1"
	if _, ok := controller.ChatProjectMessage(ctx, message); !ok {
		t.Fatal("managed chat cannot address a remote task without a cached mapping")
	}
	for _, change := range []func(*actionclass.Request){
		func(r *actionclass.Request) { r.Actor.UserID = "another" },
		func(r *actionclass.Request) { r.Actor.Source = actionclass.SourceManagedToken },
		func(r *actionclass.Request) { r.Actor.Role = actionclass.RoleWorker },
		func(r *actionclass.Request) { r.Actor.SessionKey = peer; r.Target.SessionKey = peer },
		func(r *actionclass.Request) { r.Target.TaskID = "" },
		func(r *actionclass.Request) { r.Action = actionclass.ActionTaskStart },
		func(r *actionclass.Request) { r.Target.ProjectRef.ProjectID = "stale" },
	} {
		altered := message
		change(&altered)
		if _, ok := controller.ChatProjectMessage(ctx, altered); ok {
			t.Errorf("invalid task message %+v", altered)
		}
	}
	binding, ok := h.OutgoingSessionLink(ctx, q)
	receiver := sessionLinkPolicy{app: appCtx, nodeName: "peer", nodeID: "host", instanceID: "peer-id", projects: projects}
	if !ok || !receiver.accept(ctx, "node-id", "source", a, "receiver", b, binding) ||
		receiver.accept(ctx, "node-id", "source", a, "receiver", peer, binding) ||
		receiver.accept(ctx, "peer-id", "source", a, "receiver", b, binding) {
		t.Fatal("remote recipient validation failed")
	}
	reply := reverse
	reply.Actor.NodeID, reply.Target.NodeID = "peer", "node-id"
	back, ok := receiver.outgoing(ctx, reply)
	if !ok || !h.AcceptSessionLink(ctx, "peer-id", "receiver", b, "source", a, back) {
		t.Fatal("remote reply blocked without a reverse grant")
	}
	if h.AcceptSessionLink(ctx, "peer-id", "receiver", b, "source", a, api.SessionLinkBinding{}) {
		t.Fatal("missing account on remote delivery")
	}
	closed := chat("source")
	if _, err := sourceMgr.Close(ctx, closed); err != nil {
		t.Fatal(err)
	}
	same.Target.SessionKey = closed
	deny(same)
	if h.AcceptSessionLink(ctx, "peer-id", "receiver", b, "source", closed, back) {
		t.Fatal("closed chat accepted remote delivery")
	}
	other := &api.AppContext{Dirs: dirs}
	other.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "peer"}, "other")
	receiver.app = other
	if receiver.accept(ctx, "node-id", "source", a, "receiver", b, binding) {
		t.Fatal("remote delivery crossed accounts")
	}
	receiver.app = appCtx
	shared.sessionLinks = []SessionLink{{UserID: "acct", FromRoot: "source", FromSession: a, ToRoot: "receiver", ToSession: b, ExpiresAt: time.Now().Add(-time.Hour)}}
	h = makeHandler()
	if d := h.LocalAgentAuthority.Authorize(ctx, req); !d.Allowed {
		t.Fatal("expired legacy config blocked send", d)
	}
	mgr, err := appCtx.GetSessionManager("receiver")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = mgr.SetArchived(ctx, b, true); err != nil {
		t.Fatal(err)
	}
	deny(req)
	if receiver.accept(ctx, "node-id", "source", a, "receiver", b, binding) {
		t.Fatal("remote delivery to archived chat")
	}
	if err = h.TargetExecutionRecheck(ctx, req); err == nil {
		t.Fatal("archived receiver passed recheck")
	}
	if _, err = mgr.SetArchived(ctx, b, false); err != nil {
		t.Fatal(err)
	}
	if _, err = projects.RegisterRoot(controlsync.RootObservation{NodeID: "node-id", RootID: "receiver", RootInstance: "inst-new"}); err != nil {
		t.Fatal(err)
	}
	deny(req)
	if err = h.TargetExecutionRecheck(ctx, req); err == nil {
		t.Fatal("mismatched root instance passed recheck")
	}
	if _, err = projects.Unbind("node-id", "receiver"); err != nil {
		t.Fatal(err)
	}
	deny(req)
}

func TestManagedTaskMessageRespectsExplicitRevocation(t *testing.T) {
	projects, err := controlsync.NewProjectMapAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ref, err := projects.RegisterRoot(controlsync.RootObservation{NodeID: "worker", RootID: "target", RootInstance: "inst"})
	if err != nil {
		t.Fatal(err)
	}
	owners, err := controlsync.NewProjectOwnerIndexAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = owners.AssignOwner(projects, ref, "acct")
	if err != nil {
		t.Fatal(err)
	}
	r := &lifecycleAuthorityResolver{owners: owners}
	check := func(task string) bool { return r.chatNotRevoked(ref, "acct", "ordinary", task) }
	if !check("task_1") {
		t.Fatal("missing old grant blocked communication")
	}
	for _, task := range []string{"task_1", ""} {
		grant := controlsync.ProjectMandate{ActorID: "acct", Role: string(actionclass.RoleChat), TaskID: task, SessionKey: "ordinary", Generation: 1, DecisionVersion: 1, Scopes: []string{"read"}, ExpiresAt: time.Now().Add(time.Hour)}
		if _, err = owners.GrantWorkMandate(projects, ref, grant); err != nil {
			t.Fatal(err)
		}
		if _, err = owners.RevokeWorkMandate(ref.ProjectID, "acct", grant.Role, task, "ordinary"); err != nil {
			t.Fatal(err)
		}
		if check("task_1") || check("task_2") != (task != "") {
			t.Fatalf("wrong revocation scope for %q", task)
		}
	}
}
