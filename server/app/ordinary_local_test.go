package app

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

func TestOrdinaryLocalNodeTasks(t *testing.T) {
	for _, role := range []nodeinfo.Role{nodeinfo.RoleWorker, nodeinfo.RoleEdge} {
		t.Run(string(role), func(t *testing.T) {
			useLCGrantCapabilityProvider(t)
			f := newLCGrantFixture(t)
			ctx := prmNewCtx(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cfg := agent.Config{Agents: []agent.Definition{{Name: "claude", Command: exe, Protocol: agent.ProtocolClaudeSDK}}}
			f.shared.pool = agent.NewPool(cfg)
			reg := agentgw.NewCallerRegistry()
			f.shared.callerRegistry = reg
			mgr, ws := prmBuildWorkspaceRole(t, ctx, f.shared, role)
			mgr.SetNodeIdentity(lcGrantNodeID, "ordinary-node")
			ws.Kanban.SetWriterGate(kanban.NewWriterGate())
			runner := &lifecycleRunner{}
			ws.Kanban.SetWorkflowNodeRunner(runner)
			root, err := ws.Dirs.Upsert(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			sessions, err := ws.GetSessionManager(root.ID)
			if err != nil {
				t.Fatal(err)
			}
			chat, err := sessions.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
			if err != nil {
				t.Fatal(err)
			}
			h := mgr.NewHTTPHandler(ws, "test")
			wireApprovalLedger(ws, h)
			fixture := &lifecycleAuthorityFixture{t: t, handler: h}
			token := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: "ordinary-node", RootID: root.ID, SessionKey: chat.Key, Role: agentgw.RoleChat})
			forged := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: "ordinary-node", RootID: root.ID, SessionKey: "does-not-exist", Role: agentgw.RoleChat})
			createPath := "/local/api/agent/tasks?root=" + root.ID
			if f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
				t.Fatal("root unexpectedly mapped")
			}
			bad := fixture.do("POST", createPath, forged, `{"input":"forged"}`)
			if bad.Code != 403 {
				t.Fatalf("unmapped forged session: %d %s", bad.Code, bad.Body)
			}
			for _, badRoot := range []struct{ path, body string }{
				{createPath, `{"root_id":"other","input":"wrong root"}`},
				{createPath + "&root_id=other", `{"input":"wrong root"}`},
				{createPath + "&root=other", `{"input":"wrong root"}`},
			} {
				bad := fixture.do("POST", badRoot.path, token, badRoot.body)
				if bad.Code != 400 {
					t.Fatalf("mismatched roots: %d %s", bad.Code, bad.Body)
				}
			}
			for i := 0; i < 2; i++ {
				rec := fixture.do("POST", createPath, token, `{"input":"ordinary local task","start_immediately":false}`)
				if rec.Code != 200 {
					t.Fatalf("create %d: %d %s", i, rec.Code, rec.Body)
				}
				created := decodeLifecycleBody(t, rec)
				if created["dispatch_error"] != nil {
					t.Fatalf("create dispatch error: %v", created)
				}
				id := fmt.Sprint(created["task"].(map[string]any)["id"])
				rec = fixture.do("POST", "/local/api/agent/tasks/"+id+"/start?root="+root.ID, token, `{}`)
				if rec.Code != 200 {
					t.Fatalf("start %d: %d %s", i, rec.Code, rec.Body)
				}
				started := decodeLifecycleBody(t, rec)
				if started["dispatch_error"] != nil {
					t.Fatalf("start dispatch error: %v", started)
				}
				deadline := time.Now().Add(15 * time.Second)
				for runner.calls.Load() < int32(i+1) && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
				if got := runner.calls.Load(); got != int32(i+1) {
					t.Fatalf("runner calls after task %d: %d", i, got)
				}
				idle, cancel := context.WithTimeout(ctx, 15*time.Second)
				err := ws.Kanban.WaitRunflowIdle(idle, root.ID, id)
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				detail, err := ws.Kanban.GetTask(ctx, root.ID, id)
				if err != nil || detail.Task.RunflowID == "" {
					t.Fatalf("run missing: %+v %v", detail, err)
				}
				store, err := ws.Kanban.TaskStoreForRoot(root.ID)
				if err != nil {
					t.Fatal(err)
				}
				run, err := store.RunflowByID(ctx, detail.Task.RunflowID)
				if err != nil || run == nil {
					t.Fatalf("run lookup: %+v %v", run, err)
				}
				if got := runner.calls.Load(); got != int32(i+1) {
					t.Fatalf("runner calls after task %d: %d", i, got)
				}
			}
			if !f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
				t.Fatal("first task did not register project")
			}
			ref, found, err := f.projects.Resolve(lcGrantNodeID, root.ID)
			if err != nil || !found {
				t.Fatalf("resolve project: %v", err)
			}
			store, err := ws.Kanban.TaskStoreForRoot(root.ID)
			if err != nil {
				t.Fatal(err)
			}
			own := kanban.NewProjectOwnership(store, ref.NodeID, nil)
			_, err = own.RequestProjectStop(ctx, ref, kanban.ProjectStopRequest{RequestID: "ordinary-stop", ActionID: "ordinary-blocked", TargetNodeID: ref.NodeID, TargetRootID: root.ID, Reachable: true})
			if err != nil {
				t.Fatal(err)
			}
			stop := fixture.do("POST", createPath+"&action_id=ordinary-blocked", token, `{"input":"stopped"}`)
			if stop.Code != 403 {
				t.Fatalf("stop: %d %s", stop.Code, stop.Body)
			}
			version, err := own.ProjectDecisionVersion(ctx, ref.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.owners.GrantWorkMandate(f.projects, ref, controlsync.ProjectMandate{ActorID: ws.RuntimeUserID(), Role: "chat", SessionKey: chat.Key, Generation: 1, DecisionVersion: version, Scopes: []string{"task.create"}, ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.owners.RevokeWorkMandate(ref.ProjectID, ws.RuntimeUserID(), "chat", "", chat.Key); err != nil {
				t.Fatal(err)
			}
			revoked := fixture.do("POST", createPath, token, `{"input":"revoked"}`)
			if revoked.Code != 403 {
				t.Fatalf("revocation: %d %s", revoked.Code, revoked.Body)
			}
			// A second valid chat distinguishes link failure from the revoked record.
			chat2, err := sessions.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
			if err != nil {
				t.Fatal(err)
			}
			token = reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: "ordinary-node", RootID: root.ID, SessionKey: chat2.Key, Role: agentgw.RoleChat})
			mgr.shared.projectPrimaryLink = &lifecyclePrimaryLink{available: false}
			disconnected := &lifecycleAuthorityFixture{t: t, handler: mgr.NewHTTPHandler(ws, "test")}
			denied := disconnected.do("POST", createPath, token, `{"input":"disconnected"}`)
			if denied.Code != 403 {
				t.Fatalf("explicit disconnect: %d %s", denied.Code, denied.Body)
			}
		})
	}
}

func TestOrdinaryLocalProfileTasks(t *testing.T) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.shared.pool = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Command: exe, Protocol: agent.ProtocolClaudeSDK}}})
	reg := agentgw.NewCallerRegistry()
	f.shared.callerRegistry = reg
	mgr, _ := prmBuildWorkspaceRole(t, ctx, f.shared, nodeinfo.RoleWorker)
	mgr.SetBaseDir(t.TempDir())
	if _, err = f.shared.auth.Create("bob", "secret", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	previous := workspaceBuildTestSeam
	workspaceBuildTestSeam = workspaceBuildSeam{routerAgent: func(*api.AppContext) kanban.RouterAgent { return newLCSupervisorAgent() }}
	defer func() { workspaceBuildTestSeam = previous }()
	ws, err := mgr.Workspace("bob")
	if err != nil {
		t.Fatal(err)
	}
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := ws.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := sessions.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	h := mgr.NewHTTPHandler(ws, "test")
	wireApprovalLedger(ws, h)
	fixture := &lifecycleAuthorityFixture{t: t, handler: h}
	token := reg.Issue(agentgw.CallerIdentity{UserID: ws.RuntimeUserID(), NodeName: lcGrantNodeID, RootID: root.ID, SessionKey: chat.Key, Role: agentgw.RoleChat})
	for i := 0; i < 2; i++ {
		rec := fixture.do("POST", "/local/api/agent/tasks?root="+root.ID, token, `{"input":"profile task"}`)
		if rec.Code != 200 {
			t.Fatalf("profile create %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if !ws.ChatProjects.HasProjectHistory(lcGrantNodeID, root.ID) || f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
		t.Fatal("project resolved outside profile")
	}
}
