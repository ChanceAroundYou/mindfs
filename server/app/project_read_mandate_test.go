package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	projectref "mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/nodeinfo"
)

// TestLCProjectReadMandate 验证控制节点只读委托窄入口（G-WTQ P2）：
// 签发、重启恢复、撤销、错代、错账户、非主控与换绑。

// prmBuildWorkspace 与 lcBuildGrantWorkspace 同型，但返回 workspaceManager
// 本体（窄入口挂在 manager 上），并保留假 Router Agent 隔离。
func prmBuildWorkspace(t *testing.T, ctx context.Context, shared sharedServices) (*workspaceManager, *api.AppContext) {
	return prmBuildWorkspaceRole(t, ctx, shared, "controller")
}

func prmBuildWorkspaceRole(t *testing.T, ctx context.Context, shared sharedServices, role nodeinfo.Role) (*workspaceManager, *api.AppContext) {
	t.Helper()
	shared.routerConfig = mindfs.RouterConfig{
		Mode: mindfs.RouterModeRoute, Agent: "claude", Effort: "low",
		TurnTimeout: 20 * time.Second, IdleClose: time.Hour,
	}
	prev := workspaceBuildTestSeam
	workspaceBuildTestSeam = workspaceBuildSeam{
		routerAgent: func(*api.AppContext) mindfs.RouterAgent { return newLCSupervisorAgent() },
	}
	defer func() { workspaceBuildTestSeam = prev }()
	mgr := newWorkspaceManager(ctx, shared)
	mgr.SetNodeIdentity(lcGrantNodeID, lcGrantNodeID)
	mgr.SetRole(role)
	ws, err := mgr.Workspace(shared.auth.PrimaryUserID())
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	// Join the supervisor before TempDir teardown can trigger missing-root writes.
	t.Cleanup(ws.Kanban.StopProjectDialogSupervisor)
	return mgr, ws
}

// prmNewCtx 起一个带清理的上下文。
func prmNewCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// prmOwnersDir 从夹具设置的 XDG_CONFIG_HOME 推导负责人索引目录，供重启时
// 从盘上重新打开。夹具若不再经 t.Setenv 设置该变量，这里会显式失败。
func prmOwnersDir(t *testing.T, f *lcGrantFixture) string {
	t.Helper()
	cfgDir := os.Getenv("XDG_CONFIG_HOME")
	if cfgDir == "" {
		t.Fatal("XDG_CONFIG_HOME not set by grant fixture")
	}
	dir := filepath.Join(cfgDir, "mindfs", "project-router-owners")
	if _, err := os.Stat(filepath.Join(dir, "project_owner_index.json")); err != nil {
		t.Fatalf("owner index file missing: %v", err)
	}
	return dir
}

func prmIssue(t *testing.T, mgr *workspaceManager, ws *api.AppContext, ctx context.Context,
	ref projectref.ProjectRef, gen int64, ttl time.Duration) ProjectReadMandateResult {
	t.Helper()
	res, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
		Action: ProjectReadMandateIssue, Ref: ref,
		ActorID: mindfs.ProjectMainContextKey, ExpectedGeneration: gen,
		ExpiresAt: time.Now().Add(ttl),
	})
	if err != nil {
		t.Fatalf("issue gen %d: %v", gen, err)
	}
	return res
}

func TestLCProjectReadMandate(t *testing.T) {
	t.Run("签发并被生产解析接受", func(t *testing.T) {
		useLCGrantCapabilityProvider(t)
		f := newLCGrantFixture(t)
		ctx := prmNewCtx(t)
		mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
		_, ref := lcGrantSetupProject(t, f, ctx, ws, "issue")

		res := prmIssue(t, mgr, ws, ctx, ref, 1, time.Hour)
		m := res.Mandate
		if m.Revoked || m.Generation != 1 || m.TaskID != "" || m.SessionKey != "" {
			t.Fatalf("issued mandate=%+v", m)
		}
		if m.Role != string(actionclass.RoleRouter) || !mandateHasScope(m.Scopes, actionclass.ScopeRead) ||
			len(m.Scopes) != 1 {
			t.Fatalf("issued mandate role/scopes=%q/%v", m.Role, m.Scopes)
		}
		if m.ActorID != mindfs.ProjectMainContextKey || m.DecisionVersion != res.DecisionVersion {
			t.Fatalf("issued mandate actor/version=%+v result=%+v", m, res)
		}
		if !m.ExpiresAt.After(time.Now().UTC()) {
			t.Fatalf("issued mandate expires=%v", m.ExpiresAt)
		}
		// 生产解析链（当前映射 + 负责人绑定 + 有效委托 + 决定版本 + 能力）必须接受它。
		// 解析器与工作区装配时一样捕获假 Agent 能力，再恢复测试注入点。
		prev := workspaceBuildTestSeam
		workspaceBuildTestSeam.routerAgent = func(*api.AppContext) mindfs.RouterAgent { return newLCSupervisorAgent() }
		src := newProjectDialogReadGrantSource(mgr, ws.Kanban)
		workspaceBuildTestSeam = prev
		req := mindfs.ProjectDialogReadGrantRequest{
			ProjectID: ref.ProjectID, ContextKey: mindfs.ProjectMainContextKey,
			OwnerID: mindfs.ProjectMainContextKey, RootID: ref.RootID,
			// RootPath 在本层只要求非空，不做磁盘核对；给确定性占位即可。
			RootPath: filepath.Join(os.TempDir(), ref.RootID), Ref: ref, Adapter: "claude",
		}
		grant, err := src.ResolveProjectDialogReadGrant(ctx, req)
		if err != nil {
			t.Fatalf("resolve after issue: %v", err)
		}
		if grant.WorkspaceOwner {
			t.Fatal("legacy delegated grant marked workspace owner")
		}
		if grant.MandateGeneration != 1 || grant.ActorID != mindfs.ProjectMainContextKey ||
			grant.ProjectID != ref.ProjectID || grant.RootID != ref.RootID {
			t.Fatalf("resolved grant=%+v", grant)
		}
		// 同一真实解析器须拒绝错误绑定，并在撤销后立即拒绝原请求。
		wrong := req
		wrong.Ref.Revision++
		if grant, err := src.ResolveProjectDialogReadGrant(ctx, wrong); err == nil || grant != nil {
			t.Fatalf("mismatched binding accepted: %+v, %v", grant, err)
		}
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref,
			ActorID: mindfs.ProjectMainContextKey, ExpectedGeneration: 1,
		}); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		if grant, err := src.ResolveProjectDialogReadGrant(ctx, req); err == nil || grant != nil {
			t.Fatalf("revoked mandate accepted: %+v, %v", grant, err)
		}
	})

	t.Run("重启恢复、重放不复活、迟到撤销不误伤新代次", func(t *testing.T) {
		f := newLCGrantFixture(t)
		ctx1, cancel1 := context.WithCancel(context.Background())
		mgr1, ws1 := prmBuildWorkspace(t, ctx1, f.shared)
		_, ref := lcGrantSetupProject(t, f, ctx1, ws1, "restart")
		prmIssue(t, mgr1, ws1, ctx1, ref, 1, time.Hour)
		ownersDir := prmOwnersDir(t, f)

		cancel1()
		lcWaitFor(t, "first supervisor stop", func() bool {
			return len(ws1.Kanban.ProjectDialogSupervisorStatus()) == 0
		})

		// 服务停机期间持久化的委托须从盘上恢复；负责人索引重开自同一目录。
		reopened, err := controlsync.NewProjectOwnerIndexAt(ownersDir)
		if err != nil {
			t.Fatalf("reopen owner index: %v", err)
		}
		if stored, ok, _ := reopened.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", ""); !ok || stored.Revoked || stored.Generation != 1 {
			t.Fatalf("persisted mandate=%+v ok=%v", stored, ok)
		}
		shared2 := f.shared
		shared2.projectOwnerIndex = reopened
		ctx2 := prmNewCtx(t)
		mgr2, ws2 := prmBuildWorkspace(t, ctx2, shared2)

		// 同代重放被拒，委托不被复活。
		if _, err := mgr2.ApplyProjectReadMandate(ctx2, ws2, ProjectReadMandateInput{
			Action: ProjectReadMandateIssue, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1, ExpiresAt: time.Now().Add(2 * time.Hour),
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("replayed issue err=%v", err)
		}
		if stored, ok, _ := reopened.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", ""); !ok || stored.Revoked || stored.Generation != 1 {
			t.Fatalf("mandate revived by replay=%+v ok=%v", stored, ok)
		}
		// 代次 1 的迟到撤销不得误伤代次 2。
		prmIssue(t, mgr2, ws2, ctx2, ref, 2, 2*time.Hour)
		if _, err := mgr2.ApplyProjectReadMandate(ctx2, ws2, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1,
		}); !errors.Is(err, controlsync.ErrProjectReadMandateGenerationStale) {
			t.Fatalf("stale revoke after restart err=%v", err)
		}
		if stored, ok, _ := reopened.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", ""); !ok || stored.Revoked || stored.Generation != 2 {
			t.Fatalf("mandate after stale revoke=%+v ok=%v", stored, ok)
		}
		if _, err := mgr2.ApplyProjectReadMandate(ctx2, ws2, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 2,
		}); err != nil {
			t.Fatalf("revoke gen 2 after restart: %v", err)
		}
		if stored, ok, _ := reopened.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", ""); !ok || !stored.Revoked {
			t.Fatalf("mandate after revoke=%+v ok=%v", stored, ok)
		}
	})

	t.Run("撤销", func(t *testing.T) {
		f := newLCGrantFixture(t)
		ctx := prmNewCtx(t)
		mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
		_, ref := lcGrantSetupProject(t, f, ctx, ws, "revoke")
		prmIssue(t, mgr, ws, ctx, ref, 1, time.Hour)

		res, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref,
			ActorID: mindfs.ProjectMainContextKey, ExpectedGeneration: 1,
		})
		if err != nil {
			t.Fatalf("revoke: %v", err)
		}
		if !res.Mandate.Revoked || res.Mandate.Generation != 1 {
			t.Fatalf("revoked mandate=%+v", res.Mandate)
		}
		stored, ok, err := f.owners.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", "")
		if err != nil || !ok || !stored.Revoked {
			t.Fatalf("stored mandate=%+v ok=%v err=%v", stored, ok, err)
		}
		// 幂等重放：已撤销时不再改写，也不复活。
		again, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref,
			ActorID: mindfs.ProjectMainContextKey, ExpectedGeneration: 1,
		})
		if err != nil || !again.Mandate.Revoked {
			t.Fatalf("idempotent revoke=%+v err=%v", again, err)
		}
	})

	t.Run("错代拒绝", func(t *testing.T) {
		f := newLCGrantFixture(t)
		ctx := prmNewCtx(t)
		mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
		_, ref := lcGrantSetupProject(t, f, ctx, ws, "wrong-gen")
		prmIssue(t, mgr, ws, ctx, ref, 1, time.Hour)

		// 同代重签被拒（不能重放复活）。
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateIssue, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1, ExpiresAt: time.Now().Add(2 * time.Hour),
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("replay issue err=%v", err)
		}
		// 提升到代次 2 后，代次 1 的迟到撤销不得误伤新代次。
		prmIssue(t, mgr, ws, ctx, ref, 2, 2*time.Hour)
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1,
		}); !errors.Is(err, ErrProjectReadMandateDenied) ||
			!errors.Is(err, controlsync.ErrProjectReadMandateGenerationStale) {
			t.Fatalf("stale revoke err=%v", err)
		}
		stored, ok, _ := f.owners.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", "")
		if !ok || stored.Revoked || stored.Generation != 2 {
			t.Fatalf("mandate after stale revoke=%+v ok=%v", stored, ok)
		}
		// 期望代次正确时撤销落到新代次。
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 2,
		}); err != nil {
			t.Fatalf("revoke gen 2: %v", err)
		}
	})

	t.Run("错账户拒绝", func(t *testing.T) {
		f := newLCGrantFixture(t)
		ctx := prmNewCtx(t)
		mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
		_, ref := lcGrantSetupProject(t, f, ctx, ws, "wrong-actor")
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateIssue, Ref: ref, ActorID: "intruder-account",
			ExpectedGeneration: 1, ExpiresAt: time.Now().Add(time.Hour),
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("wrong actor issue err=%v", err)
		}
		if _, ok, _ := f.owners.WorkMandate(ref.ProjectID, "intruder-account",
			string(actionclass.RoleRouter), "", ""); ok {
			t.Fatal("mandate written for wrong actor")
		}
		if _, ok, _ := f.owners.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", ""); ok {
			t.Fatal("mandate written for correct actor despite wrong-actor request")
		}
	})

	t.Run("非主控拒绝", func(t *testing.T) {
		f := newLCGrantFixture(t)
		ctx := prmNewCtx(t)
		_, ws := prmBuildWorkspace(t, ctx, f.shared)
		_, ref := lcGrantSetupProject(t, f, ctx, ws, "non-controller")

		workerMgr := newWorkspaceManager(ctx, f.shared)
		workerMgr.SetNodeIdentity(lcGrantNodeID, lcGrantNodeID)
		workerMgr.SetRole("worker")
		if _, err := workerMgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateIssue, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1, ExpiresAt: time.Now().Add(time.Hour),
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("worker issue err=%v", err)
		}
		if _, ok, _ := f.owners.WorkMandate(ref.ProjectID, mindfs.ProjectMainContextKey,
			string(actionclass.RoleRouter), "", ""); ok {
			t.Fatal("mandate written from non-controller node")
		}
	})

	t.Run("换绑后旧绑定拒绝、新绑定需新签发", func(t *testing.T) {
		f := newLCGrantFixture(t)
		ctx := prmNewCtx(t)
		mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
		_, refOld := lcGrantSetupProject(t, f, ctx, ws, "rebind-a")
		other, err := f.projects.RegisterRoot(controlsync.RootObservation{
			NodeID: lcGrantNodeID, RootID: "prm-other-root", RootInstance: "ri-prm-other", Name: "rebind-b",
		})
		if err != nil {
			t.Fatal(err)
		}
		prmIssue(t, mgr, ws, ctx, refOld, 1, time.Hour)

		refNew, err := f.projects.Bind(controlsync.BindRequest{
			NodeID: lcGrantNodeID, RootID: refOld.RootID, RootInstance: refOld.RootInstance,
			ProjectID: other.ProjectID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if refNew.ProjectID == refOld.ProjectID || refNew.Revision <= refOld.Revision {
			t.Fatalf("rebind ref=%+v old=%+v", refNew, refOld)
		}
		if _, err := ws.Kanban.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{
			RootID: refOld.RootID, Ref: refNew, ContextKey: mindfs.ProjectMainContextKey,
		}); err != nil {
			t.Fatal(err)
		}

		// 旧绑定既不能续签也不能撤销：已不是当前活动映射。
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateIssue, Ref: refOld, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 2, ExpiresAt: time.Now().Add(time.Hour),
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("stale issue err=%v", err)
		}
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: refOld, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1,
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("stale revoke err=%v", err)
		}
		// 新绑定是另一个项目，必须自己签发。
		prmIssue(t, mgr, ws, ctx, refNew, 1, time.Hour)
	})

	t.Run("缺一拒绝与无主对话拒绝", func(t *testing.T) {
		f := newLCGrantFixture(t)
		ctx := prmNewCtx(t)
		mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
		_, ref := lcGrantSetupProject(t, f, ctx, ws, "missing")

		cases := []struct {
			name string
			in   ProjectReadMandateInput
		}{
			{"无动作", ProjectReadMandateInput{Ref: ref, ActorID: mindfs.ProjectMainContextKey,
				ExpectedGeneration: 1, ExpiresAt: time.Now().Add(time.Hour)}},
			{"无代次", ProjectReadMandateInput{Action: ProjectReadMandateIssue, Ref: ref,
				ActorID: mindfs.ProjectMainContextKey, ExpiresAt: time.Now().Add(time.Hour)}},
			{"无过期时间", ProjectReadMandateInput{Action: ProjectReadMandateIssue, Ref: ref,
				ActorID: mindfs.ProjectMainContextKey, ExpectedGeneration: 1}},
			{"过期时间在过去", ProjectReadMandateInput{Action: ProjectReadMandateIssue, Ref: ref,
				ActorID: mindfs.ProjectMainContextKey, ExpectedGeneration: 1,
				ExpiresAt: time.Now().Add(-time.Minute)}},
			{"无账户", ProjectReadMandateInput{Action: ProjectReadMandateIssue, Ref: ref,
				ExpectedGeneration: 1, ExpiresAt: time.Now().Add(time.Hour)}},
			{"绑定不完整", ProjectReadMandateInput{Action: ProjectReadMandateIssue,
				Ref: projectRefWithoutRevision(ref), ActorID: mindfs.ProjectMainContextKey,
				ExpectedGeneration: 1, ExpiresAt: time.Now().Add(time.Hour)}},
		}
		for _, c := range cases {
			if _, err := mgr.ApplyProjectReadMandate(ctx, ws, c.in); !errors.Is(err, ErrProjectReadMandateDenied) {
				t.Fatalf("%s: err=%v, want denied", c.name, err)
			}
		}
		// 已映射但无主对话：拒绝签发。
		bare, err := f.projects.RegisterRoot(controlsync.RootObservation{
			NodeID: lcGrantNodeID, RootID: "prm-bare-root", RootInstance: "ri-prm-bare", Name: "no-main",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateIssue, Ref: bare, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1, ExpiresAt: time.Now().Add(time.Hour),
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("no-main issue err=%v", err)
		}
		// 撤销不存在的委托：明确拒绝。
		if _, err := mgr.ApplyProjectReadMandate(ctx, ws, ProjectReadMandateInput{
			Action: ProjectReadMandateRevoke, Ref: ref, ActorID: mindfs.ProjectMainContextKey,
			ExpectedGeneration: 1,
		}); !errors.Is(err, ErrProjectReadMandateDenied) {
			t.Fatalf("revoke-missing err=%v", err)
		}
	})
}

func projectRefWithoutRevision(ref projectref.ProjectRef) projectref.ProjectRef {
	out := ref
	out.Revision = 0
	return out
}

// TestLCProjectReadMandateScopeConstants 钉住窄入口常量与 actionclass 同值；
// controlsync 不能导入 actionclass，一致性只能靠这条测试。
func TestLCProjectReadMandateScopeConstants(t *testing.T) {
	if controlsync.ProjectReadMandateRole != string(actionclass.RoleRouter) ||
		controlsync.ProjectReadMandateScope != actionclass.ScopeRead {
		t.Fatalf("controlsync constants drifted: role=%q scope=%q",
			controlsync.ProjectReadMandateRole, controlsync.ProjectReadMandateScope)
	}
}
