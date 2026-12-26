package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

func TestSessionLinkAfterProjectRegistration(t *testing.T) {
	ctx := t.Context()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	parent := t.TempDir()
	dirs := fs.NewRegistry(filepath.Join(parent, "roots.json"))
	ws := &api.AppContext{Dirs: dirs}
	ws.Kanban = kanban.NewService(ws)
	ws.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "主控"}, "acct")
	dir := filepath.Join(parent, "mindfs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := dirs.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := ws.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat := func() string {
		m, err := mgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		return m.Key
	}
	a, b := chat(), chat()
	projects, err := controlsync.NewProjectMapAt(parent)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := controlsync.NewProjectOwnerIndexAt(parent)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(l SessionLink) *api.HTTPHandler {
		h := &api.HTTPHandler{AppContext: ws, NodeID: "home", NodeName: "主控", NodeRole: nodeinfo.RoleController}
		wireLifecycleAuthority(h, sharedServices{projectMap: projects, projectOwnerIndex: owners, sessionLinks: []SessionLink{l}}, ws.Kanban)
		return h
	}
	req := actionclass.Request{
		Actor:  actionclass.ManagedActor{UserID: "acct", NodeID: "主控", RootID: root.ID, SessionKey: a, Resolved: true, Role: actionclass.RoleChat, Source: actionclass.SourceSessionChannel},
		Target: actionclass.Target{NodeID: "主控", RootID: root.ID, SessionKey: b, State: actionclass.TargetActive}, Action: actionclass.ActionSessionSend}
	check := func(h *api.HTTPHandler, q actionclass.Request, want bool) {
		t.Helper()
		d := h.LocalAgentAuthority.Authorize(ctx, q)
		err := h.TargetExecutionRecheck(ctx, q)
		if d.Allowed != want || (err == nil) != want || (want && (len(d.Scopes) != 1 || d.Scopes[0] != "session.send:"+q.Target.SessionKey)) {
			t.Fatalf("want allow=%v, decision=%+v, recheck=%v", want, d, err)
		}
	}
	l := SessionLink{UserID: "acct", FromRoot: root.ID, FromSession: a, ToRoot: root.ID, ToSession: b, ExpiresAt: time.Now().Add(time.Hour)}
	legacy := mk(l)
	check(legacy, req, true)
	ref, err := projects.RegisterRoot(controlsync.RootObservation{NodeID: "home", RootID: root.ID, RootInstance: pilotRootInstance("home", root)})
	if err != nil {
		t.Fatal(err)
	}
	check(legacy, req, false)
	bind := func(link SessionLink, from, to controlsync.ProjectRef) SessionLink {
		raw, _ := json.Marshal(link)
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		v["from_project"], v["to_project"] = from, to
		raw, _ = json.Marshal(v)
		if err := json.Unmarshal(raw, &link); err != nil {
			t.Fatal(err)
		}
		return link
	}
	local := mk(bind(l, ref, ref))
	check(local, req, true)
	req.Target.ProjectRef = ref
	check(local, req, true)
	bad := ref
	bad.Revision++
	check(mk(bind(l, bad, ref)), req, false)
	check(mk(bind(l, ref, bad)), req, false)
	expired := l
	expired.ExpiresAt = time.Now().Add(-time.Minute)
	check(mk(bind(expired, ref, ref)), req, false)
	remote := l
	remote.FromNodeID = "home"
	remote.ToNodeID = "fn-id"
	remote.ToRoot = "CMAI"
	remote.ToSession = "peer"
	q := req
	q.Target = actionclass.Target{NodeID: "fn-id", RootID: "CMAI", SessionKey: "peer", State: actionclass.TargetActive}
	check(mk(remote), q, false)
	routed := mk(bind(remote, ref, controlsync.ProjectRef{}))
	check(routed, q, true)
	wrong := q
	wrong.Actor.Role = actionclass.RoleWorker
	wrong.Actor.TaskID = "task"
	if routed.LocalAgentAuthority.Authorize(ctx, wrong).Allowed {
		t.Error("worker sent over chat link")
	}
	wrong = q
	wrong.Target.RootID = "other"
	check(routed, wrong, false)
	wrong = q
	wrong.Target.SessionKey = "else"
	check(routed, wrong, false)
	if _, err := projects.Unbind("home", root.ID); err != nil {
		t.Fatal(err)
	}
	check(local, req, false)
	check(routed, q, false)
	if _, err := projects.RegisterRoot(controlsync.RootObservation{NodeID: "home", RootID: root.ID, RootInstance: "replacement"}); err != nil {
		t.Fatal(err)
	}
	check(routed, q, false)
}
