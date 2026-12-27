package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/api"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	projectref "mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodes"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/webpush"
)

const lcGrantNodeID = "node-grant"

type lcGrantFixture struct {
	shared   sharedServices
	projects *controlsync.ProjectMap
	owners   *controlsync.ProjectOwnerIndex
}

func newLCGrantFixture(t *testing.T) *lcGrantFixture {
	t.Helper()
	cfgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	configRoot := filepath.Join(cfgDir, "mindfs")
	if err := os.MkdirAll(configRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configRoot, "login.json"),
		[]byte(`{"password":"root-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	authStore, err := auth.EnsureStoreAt(filepath.Join(configRoot, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	prefs, err := preferences.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	nodeStore, err := nodes.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	projects, err := controlsync.NewProjectMapAt(filepath.Join(configRoot, "project-router-map"))
	if err != nil {
		t.Fatal(err)
	}
	owners, err := controlsync.NewProjectOwnerIndexAt(filepath.Join(configRoot, "project-router-owners"))
	if err != nil {
		t.Fatal(err)
	}
	shared := sharedServices{
		auth: authStore, prefs: prefs, nodes: nodeStore,
		webPush:    webpush.NewService(webpush.Config{}, webpush.NewStoreAt(configRoot)),
		pool:       agent.NewPool(agent.Config{}),
		projectMap: projects, projectOwnerIndex: owners,
	}
	return &lcGrantFixture{shared: shared, projects: projects, owners: owners}
}

// lcBuildGrantWorkspace 从真实 workspace build 构建；只替换假 Router Agent，
// 不注入 readGrant，生产授权来源由 workspace build 自己装配。
func lcBuildGrantWorkspace(t *testing.T, ctx context.Context, shared sharedServices,
	fakeAgent *lcSupervisorAgent) *api.AppContext {
	t.Helper()
	shared.routerConfig = kanban.RouterConfig{
		Mode: kanban.RouterModeRoute, Agent: "claude", Effort: "low",
		TurnTimeout: 20 * time.Second, IdleClose: time.Hour,
	}
	prev := workspaceBuildTestSeam
	workspaceBuildTestSeam = workspaceBuildSeam{
		routerAgent: func(*api.AppContext) kanban.RouterAgent { return fakeAgent },
	}
	defer func() { workspaceBuildTestSeam = prev }()
	mgr := newWorkspaceManager(ctx, shared)
	mgr.SetNodeIdentity(lcGrantNodeID, lcGrantNodeID)
	mgr.SetRole("controller")
	ws, err := mgr.Workspace(shared.auth.PrimaryUserID())
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	return ws
}

func lcNewGrantWorkspace(t *testing.T, f *lcGrantFixture, fakeAgent *lcSupervisorAgent) (
	context.Context, *api.AppContext, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx, lcBuildGrantWorkspace(t, ctx, f.shared, fakeAgent), cancel
}

func lcGrantSetupProject(t *testing.T, f *lcGrantFixture, ctx context.Context,
	ws *api.AppContext, suffix string) (string, projectref.ProjectRef) {
	t.Helper()
	projectDir := filepath.Join(t.TempDir(), "grant-project-"+suffix)
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := ws.Dirs.Upsert(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := f.projects.RegisterRoot(controlsync.RootObservation{
		NodeID: lcGrantNodeID, RootID: root.ID, RootInstance: "ri-grant-" + suffix,
		Name: "grant-project-" + suffix,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Kanban.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{
		RootID: root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey,
	}); err != nil {
		t.Fatal(err)
	}
	return root.ID, ref
}

func lcGrantReadMandate(t *testing.T, f *lcGrantFixture, ref projectref.ProjectRef,
	expiresAt time.Time) {
	t.Helper()
	if _, err := f.owners.GrantWorkMandate(f.projects, ref, controlsync.ProjectMandate{
		ActorID: kanban.ProjectMainContextKey, Role: string(actionclass.RoleRouter),
		Generation: 1, DecisionVersion: 0, Scopes: []string{actionclass.ScopeRead},
		ExpiresAt: expiresAt.UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func lcWaitGrantState(t *testing.T, svc *kanban.Service, projectID, state string) {
	t.Helper()
	lcWaitFor(t, "project "+projectID+" state "+state, func() bool {
		st, ok := lcStatusFor(svc, projectID)
		return ok && st.State == state
	})
}

var lcGrantCapabilityVerifiedAt = time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

type lcGrantCapabilityProvider struct{}

func (lcGrantCapabilityProvider) ProjectDialogReadCapability(_ context.Context,
	adapter string) (kanban.RouterReadCapability, error) {
	return kanban.RouterReadCapability{
		Adapter: adapter, Verified: true, VerifiedAt: lcGrantCapabilityVerifiedAt,
		ToolPolicyEnforced: true, WorkingDirectoryIsolated: true,
		BuiltinToolsDisabled: true, ExternalToolsDisabled: true,
	}, nil
}

func useLCGrantCapabilityProvider(t *testing.T) {
	t.Helper()
	SetProjectDialogReadCapabilityProvider(lcGrantCapabilityProvider{})
	t.Cleanup(func() { SetProjectDialogReadCapabilityProvider(nil) })
}

func TestLCProjectDialogGrantLifecycle(t *testing.T) {
	t.Run("未授权不触发", func(t *testing.T) {
		useLCGrantCapabilityProvider(t)
		f := newLCGrantFixture(t)
		agent := newLCSupervisorAgent()
		ctx, ws, _ := lcNewGrantWorkspace(t, f, agent)
		rootID, ref := lcGrantSetupProject(t, f, ctx, ws, "unauth")

		msg := lcPostDialog(t, ws.Kanban, rootID, ref, kanban.ProjectMainContextKey,
			"grant-unauth", "未授权消息")
		lcWaitGrantState(t, ws.Kanban, ref.ProjectID, kanban.ProjectDialogDispatcherStateUnauthorized)
		time.Sleep(150 * time.Millisecond)
		if calls := agent.snapshotCalls(); len(calls) != 0 {
			t.Fatalf("unauthorized agent calls=%v, want none", calls)
		}
		if got := lcReceiptState(t, ws.Kanban, rootID, msg.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("unauthorized receipt state=%s, want received", got)
		}
	})

	t.Run("重启恢复有效授权并在撤销后停止", func(t *testing.T) {
		useLCGrantCapabilityProvider(t)
		f := newLCGrantFixture(t)
		firstAgent := newLCSupervisorAgent()
		ctx1, ws1, cancel1 := lcNewGrantWorkspace(t, f, firstAgent)
		rootID, ref := lcGrantSetupProject(t, f, ctx1, ws1, "restore")
		lcWaitGrantState(t, ws1.Kanban, ref.ProjectID, kanban.ProjectDialogDispatcherStateUnauthorized)
		backlog := lcPostDialog(t, ws1.Kanban, rootID, ref, kanban.ProjectMainContextKey,
			"grant-restore", "恢复授权")
		if got := lcReceiptState(t, ws1.Kanban, rootID, backlog.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("pre-restart receipt state=%s, want received", got)
		}

		cancel1()
		lcWaitFor(t, "first supervisor stop", func() bool {
			return len(ws1.Kanban.ProjectDialogSupervisorStatus()) == 0
		})
		// 服务停机期间持久化的有效委托须在新 workspace 启动时恢复。
		lcGrantReadMandate(t, f, ref, time.Now().Add(time.Hour))

		restoredAgent := newLCSupervisorAgent()
		_, ws2, _ := lcNewGrantWorkspace(t, f, restoredAgent)
		lcWaitProcessed(t, ws2.Kanban, rootID, backlog)
		calls := restoredAgent.snapshotCalls()
		if len(calls) != 1 || calls[0].TurnID != "dialog:"+backlog.ID ||
			calls[0].Revision != ref.Revision {
			t.Fatalf("restored calls=%+v, want backlog revision %d", calls, ref.Revision)
		}

		if _, err := f.owners.RevokeWorkMandate(ref.ProjectID, kanban.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", ""); err != nil {
			t.Fatal(err)
		}
		lcWaitFor(t, "revoked supervisor unauthorized", func() bool {
			st, ok := lcStatusFor(ws2.Kanban, ref.ProjectID)
			return ok && st.State == kanban.ProjectDialogDispatcherStateUnauthorized && !st.Active
		})
		afterRevoke := lcPostDialog(t, ws2.Kanban, rootID, ref, kanban.ProjectMainContextKey,
			"grant-revoked", "撤销后消息")
		time.Sleep(300 * time.Millisecond)
		if got := len(restoredAgent.snapshotCalls()); got != 1 {
			t.Fatalf("agent calls after revoke=%d, want 1", got)
		}
		if got := lcReceiptState(t, ws2.Kanban, rootID, afterRevoke.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("revoked receipt state=%s, want received", got)
		}
	})

	t.Run("授权到期后无新回合", func(t *testing.T) {
		useLCGrantCapabilityProvider(t)
		f := newLCGrantFixture(t)
		agent := newLCSupervisorAgent()
		ctx, ws, _ := lcNewGrantWorkspace(t, f, agent)
		rootID, ref := lcGrantSetupProject(t, f, ctx, ws, "expiry")
		expiresAt := time.Now().UTC().Add(2 * time.Second)
		lcGrantReadMandate(t, f, ref, expiresAt)

		before := lcPostDialog(t, ws.Kanban, rootID, ref, kanban.ProjectMainContextKey,
			"grant-before-expiry", "到期前消息")
		lcWaitProcessed(t, ws.Kanban, rootID, before)
		lcWaitFor(t, "expired supervisor unauthorized", func() bool {
			if time.Now().UTC().Before(expiresAt) {
				return false
			}
			st, ok := lcStatusFor(ws.Kanban, ref.ProjectID)
			return ok && st.State == kanban.ProjectDialogDispatcherStateUnauthorized && !st.Active
		})
		after := lcPostDialog(t, ws.Kanban, rootID, ref, kanban.ProjectMainContextKey,
			"grant-after-expiry", "到期后消息")
		time.Sleep(300 * time.Millisecond)
		if got := len(agent.snapshotCalls()); got != 1 {
			t.Fatalf("agent calls after expiry=%d, want 1", got)
		}
		if got := lcReceiptState(t, ws.Kanban, rootID, after.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("expired receipt state=%s, want received", got)
		}
	})

	t.Run("换绑后旧授权不生效且新项目需新授权", func(t *testing.T) {
		useLCGrantCapabilityProvider(t)
		f := newLCGrantFixture(t)
		agent := newLCSupervisorAgent()
		ctx, ws, _ := lcNewGrantWorkspace(t, f, agent)
		rootID, refOld := lcGrantSetupProject(t, f, ctx, ws, "rebind-a")
		other, err := f.projects.RegisterRoot(controlsync.RootObservation{
			NodeID: lcGrantNodeID, RootID: "other-root-b", RootInstance: "ri-other-b", Name: "rebind-b",
		})
		if err != nil {
			t.Fatal(err)
		}
		lcGrantReadMandate(t, f, refOld, time.Now().Add(time.Hour))
		first := lcPostDialog(t, ws.Kanban, rootID, refOld, kanban.ProjectMainContextKey,
			"grant-rebind-first", "换绑前消息")
		lcWaitProcessed(t, ws.Kanban, rootID, first)

		refNew, err := f.projects.Bind(controlsync.BindRequest{
			NodeID: lcGrantNodeID, RootID: rootID, RootInstance: refOld.RootInstance,
			ProjectID: other.ProjectID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if refNew.ProjectID == refOld.ProjectID || refNew.Revision <= refOld.Revision {
			t.Fatalf("rebind ref=%+v, old=%+v", refNew, refOld)
		}
		if _, err := ws.Kanban.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{
			RootID: rootID, Ref: refNew, ContextKey: kanban.ProjectMainContextKey,
		}); err != nil {
			t.Fatal(err)
		}
		lcWaitFor(t, "rebound projects unauthorized", func() bool {
			oldStatus, oldOK := lcStatusFor(ws.Kanban, refOld.ProjectID)
			newStatus, newOK := lcStatusFor(ws.Kanban, refNew.ProjectID)
			return oldOK && !oldStatus.Active &&
				oldStatus.State == kanban.ProjectDialogDispatcherStateUnauthorized &&
				newOK && !newStatus.Active &&
				newStatus.State == kanban.ProjectDialogDispatcherStateUnauthorized
		})

		stale := lcPostDialog(t, ws.Kanban, rootID, refOld, kanban.ProjectMainContextKey,
			"grant-rebind-stale", "旧绑定消息")
		fresh := lcPostDialog(t, ws.Kanban, rootID, refNew, kanban.ProjectMainContextKey,
			"grant-rebind-new-unauth", "新绑定未授权消息")
		time.Sleep(300 * time.Millisecond)
		if got := len(agent.snapshotCalls()); got != 1 {
			t.Fatalf("agent calls before new grant=%d, want 1", got)
		}
		if got := lcReceiptState(t, ws.Kanban, rootID, stale.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("stale receipt state=%s, want received", got)
		}
		if got := lcReceiptState(t, ws.Kanban, rootID, fresh.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("fresh receipt state=%s, want received", got)
		}

		lcGrantReadMandate(t, f, refNew, time.Now().Add(time.Hour))
		freshAuthorized := lcPostDialog(t, ws.Kanban, rootID, refNew, kanban.ProjectMainContextKey,
			"grant-rebind-new", "新绑定授权消息")
		lcWaitProcessed(t, ws.Kanban, rootID, fresh, freshAuthorized)
		calls := agent.snapshotCalls()
		if len(calls) != 3 {
			t.Fatalf("rebind calls=%+v, want 3", calls)
		}
		for _, call := range calls {
			if call.TurnID == "dialog:"+stale.ID {
				t.Fatalf("stale binding dispatched: %+v", call)
			}
		}
		if calls[1].ProjectID != refNew.ProjectID || calls[1].Revision != refNew.Revision ||
			calls[2].ProjectID != refNew.ProjectID || calls[2].Revision != refNew.Revision {
			t.Fatalf("rebound calls=%+v, want project %s revision %d",
				calls, refNew.ProjectID, refNew.Revision)
		}
		if got := lcReceiptState(t, ws.Kanban, rootID, stale.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("stale receipt after new grant=%s, want received", got)
		}
	})

	t.Run("能力来源缺失时拒绝", func(t *testing.T) {
		SetProjectDialogReadCapabilityProvider(nil)
		t.Cleanup(func() { SetProjectDialogReadCapabilityProvider(nil) })
		f := newLCGrantFixture(t)
		agent := newLCSupervisorAgent()
		ctx, ws, _ := lcNewGrantWorkspace(t, f, agent)
		rootID, ref := lcGrantSetupProject(t, f, ctx, ws, "blocked")
		lcGrantReadMandate(t, f, ref, time.Now().Add(time.Hour))

		msg := lcPostDialog(t, ws.Kanban, rootID, ref, kanban.ProjectMainContextKey,
			"grant-blocked", "能力未核实")
		// Before the grant was installed the same state could still be reporting a missing mandate.
		lcWaitFor(t, "capability blocker", func() bool {
			st, ok := lcStatusFor(ws.Kanban, ref.ProjectID)
			return ok && st.State == kanban.ProjectDialogDispatcherStateUnauthorized && strings.Contains(st.LastError, "project dialog read capability blocked")
		})
		st, ok := lcStatusFor(ws.Kanban, ref.ProjectID)
		if !ok || !strings.Contains(st.LastError, "project dialog read capability blocked") {
			t.Fatalf("capability blocker status=%+v ok=%v", st, ok)
		}
		time.Sleep(150 * time.Millisecond)
		if calls := agent.snapshotCalls(); len(calls) != 0 {
			t.Fatalf("blocked agent calls=%v, want none", calls)
		}
		if got := lcReceiptState(t, ws.Kanban, rootID, msg.ID); got != kanban.ProjectInboxReceived {
			t.Fatalf("blocked receipt state=%s, want received", got)
		}
	})
}
