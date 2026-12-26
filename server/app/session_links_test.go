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

func TestLocalSessionSendGrant(t *testing.T) {
	ctx := t.Context()
	parent := t.TempDir()
	dirs := fs.NewRegistry(filepath.Join(parent, "roots.json"))
	appCtx := &api.AppContext{Dirs: dirs}
	appCtx.Kanban = kanban.NewService(appCtx)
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
	if d := makeHandler().LocalAgentAuthority.Authorize(ctx, req); d.Code != actionclass.CodeMandateMissing {
		t.Fatalf("before registration: %+v", d)
	}
	link := SessionLink{UserID: "acct", FromRoot: "source", FromSession: a, ToRoot: "receiver", ToSession: b}
	shared.sessionLinks = []SessionLink{link}
	h := makeHandler()
	d := h.LocalAgentAuthority.Authorize(ctx, req)
	if !d.Allowed || len(d.Scopes) != 1 || d.Scopes[0] != "session.send:"+b {
		t.Fatalf("exact grant on worker: %+v", d)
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
	deny(reverse)
	for _, change := range []func(*actionclass.Request){
		func(q *actionclass.Request) { q.Actor.Role = actionclass.RoleWorker; q.Actor.TaskID = "task" },
		func(q *actionclass.Request) { q.Actor.UserID = "other" },
		func(q *actionclass.Request) { q.Actor.SessionKey = "other" },
		func(q *actionclass.Request) { q.Actor.Source = actionclass.SourceManagedToken },
		func(q *actionclass.Request) { q.Target.NodeID = "other" },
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
	deny(same)
	local := link
	local.ToRoot, local.ToSession = "source", peer
	shared.sessionLinks = []SessionLink{local}
	h = makeHandler()
	if d := h.LocalAgentAuthority.Authorize(ctx, same); !d.Allowed {
		t.Errorf("explicit same-root chat link denied: %+v", d)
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
	{
		var remote SessionLink
		raw, err := json.Marshal(map[string]string{
			"user_id": "acct", "from_node_id": "node-id", "to_node_id": "peer-id",
			"from_root": "source", "from_session": a, "to_root": "receiver", "to_session": b,
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &remote); err != nil {
			t.Fatal(err)
		}
		shared.sessionLinks = []SessionLink{remote}
		h = makeHandler()
		q := req
		q.Target.NodeID = "peer-id"
		if d := h.LocalAgentAuthority.Authorize(ctx, q); !d.Allowed || len(d.Scopes) != 1 || d.Scopes[0] != "session.send:"+b {
			t.Errorf("explicit cross-node chat link denied: %+v", d)
		}
		if err := h.TargetExecutionRecheck(ctx, q); err != nil {
			t.Errorf("cross-node recheck: %v", err)
		}
		deny(req)
		wrong := q
		wrong.Target.NodeID = "other"
		deny(wrong)
		wrong = q
		wrong.Actor.Role = actionclass.RoleWorker
		wrong.Actor.TaskID = "t"
		deny(wrong)
		wrong = q
		wrong.Target.SessionKey = "unlisted"
		deny(wrong)
		wrong = q
		wrong.Actor.Source = actionclass.SourceManagedToken
		deny(wrong)
		wrong = q
		wrong.Action = actionclass.ActionSessionCompact
		deny(wrong)
		receiver := sessionLinkPolicy{links: shared.sessionLinks, app: appCtx, nodeName: "peer", nodeID: "host", instanceID: "peer-id", projects: projects}
		if !receiver.accept(ctx, "node-id", "source", a, "receiver", b, api.SessionLinkBinding{}) || receiver.accept(ctx, "other", "source", a, "receiver", b, api.SessionLinkBinding{}) || receiver.accept(ctx, "node-id", "source", a, "receiver", peer, api.SessionLinkBinding{}) {
			t.Fatal("incorrect recipient grant")
		}
		remote.ExpiresAt = time.Time{}
		shared.sessionLinks = []SessionLink{remote}
		h = makeHandler()
		deny(q)
	}
	shared.sessionLinks = []SessionLink{link, {UserID: "acct", FromRoot: "receiver", FromSession: b, ToRoot: "source", ToSession: a}}
	h = makeHandler()
	if d := h.LocalAgentAuthority.Authorize(ctx, reverse); !d.Allowed {
		t.Fatalf("explicit reverse: %+v", d)
	}
	expired := link
	expired.ExpiresAt = time.Now().Add(-time.Minute)
	shared.sessionLinks = []SessionLink{expired}
	h = makeHandler()
	deny(req)
	shared.sessionLinks = []SessionLink{link}
	h = makeHandler()
	mgr, err := appCtx.GetSessionManager("receiver")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = mgr.SetArchived(ctx, b, true); err != nil {
		t.Fatal(err)
	}
	deny(req)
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
		t.Fatal("mapped receiver passed recheck")
	}
	if _, err = projects.Unbind("node-id", "receiver"); err != nil {
		t.Fatal(err)
	}
	deny(req)
}
