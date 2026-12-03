package app

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

// 边缘在线时控制面请求必须真的发到主节点、并且**不**在本机执行；
// 数据面请求留在本机；掉线后控制面写入留在本机（离线可用）。
// 前端镜像只属于边缘：主节点自己就是产物的来源，没东西可镜像。
// 有镜像之后，handler 的静态目录要跟着镜像走 —— 否则「同步了但页面还是旧的」。
func TestControlSyncWiresUIMirrorOnlyOnEdge(t *testing.T) {
	primary := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer primary.Close()

	edgeDir, edgeStores := controlSyncFixture(t)
	edge, err := startControlSync(t.Context(), &ControlSyncOptions{
		Enabled: true, Role: controlsync.RoleEdge, InstanceID: "hasee",
		PrimaryURL: primary.URL, Token: syncTestToken, BuildVersion: "v1",
	}, nodeinfo.RoleControl, edgeDir, edgeDir, edgeStores)
	if err != nil {
		t.Fatalf("edge startControlSync: %v", err)
	}
	mirror := edge.uiMirrorOf()
	if mirror == nil {
		t.Fatal("边缘没有前端镜像：主节点不可达时页面就打不开了")
	}
	// 还没同步到任何版本时 CurrentDir 为空，调用方回落到安装目录。
	if got := mirror.CurrentDir(); got != "" {
		t.Fatalf("首次同步前不该有可用目录，实际 %q", got)
	}

	primaryDir, primaryStores := controlSyncFixture(t)
	prim, err := startControlSync(t.Context(), &ControlSyncOptions{
		Enabled: true, Role: controlsync.RolePrimary, InstanceID: "home",
		Token: syncTestToken, BuildVersion: "v1",
	}, nodeinfo.RoleControl, primaryDir, primaryDir, primaryStores)
	if err != nil {
		t.Fatalf("primary startControlSync: %v", err)
	}
	if prim.uiMirrorOf() != nil {
		t.Fatal("主节点不该装前端镜像 —— 它自己就是产物的来源")
	}
}

// 镜像装好了、指针也会切，但 handler 拿不到 provider 的话页面永远出安装目录那份：
// 症状只有「更新了但页面没变」。这里钉的是最后这一跳。
func TestControlSyncAppliesMirrorStaticDirOnlyOnEdge(t *testing.T) {
	primary := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer primary.Close()
	edgeDir, edgeStores := controlSyncFixture(t)
	edge, err := startControlSync(t.Context(), &ControlSyncOptions{
		Enabled: true, Role: controlsync.RoleEdge, InstanceID: "hasee",
		PrimaryURL: primary.URL, Token: syncTestToken, BuildVersion: "v1",
	}, nodeinfo.RoleControl, edgeDir, edgeDir, edgeStores)
	if err != nil {
		t.Fatalf("edge startControlSync: %v", err)
	}
	edgeWorkspaces := &workspaceManager{}
	edgeWorkspaces.SetHandlerDefaults("/install/web", nil)
	applyUIMirrorStaticDir(edgeWorkspaces, edge)
	if _, provider, _, _ := edgeWorkspaces.handlerDefaults(); provider == nil {
		t.Fatal("边缘装了镜像却没接到静态目录：页面会一直出安装目录那版")
	}
	// 按账户构建的 handler 才是真正服务页面的那个：provider 必须落到它身上。
	if h := edgeWorkspaces.NewHTTPHandler(nil, "v1"); h.StaticDirProvider == nil {
		t.Fatal("handler 没拿到 provider：镜像切了版本，页面还是旧的")
	}

	primaryDir, primaryStores := controlSyncFixture(t)
	prim, err := startControlSync(t.Context(), &ControlSyncOptions{
		Enabled: true, Role: controlsync.RolePrimary, InstanceID: "home",
		Token: syncTestToken, BuildVersion: "v1",
	}, nodeinfo.RoleControl, primaryDir, primaryDir, primaryStores)
	if err != nil {
		t.Fatalf("primary startControlSync: %v", err)
	}
	primaryWorkspaces := &workspaceManager{}
	primaryWorkspaces.SetHandlerDefaults("/install/web", nil)
	applyUIMirrorStaticDir(primaryWorkspaces, prim)
	if _, provider, _, _ := primaryWorkspaces.handlerDefaults(); provider != nil {
		t.Fatal("主节点不该有前端镜像 provider：它自己就是产物的来源")
	}
}

func TestControlSyncWrapRootForwardsOnlyOnEdge(t *testing.T) {
	cfgDir, stores := controlSyncFixture(t)
	var primaryHits int32
	primary := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 只数被转发的控制面请求：边缘还会自己来拉前端清单与包（UI 镜像），
		// 那是另一条链路，混进来会让这条断言变成「主节点一共收到几次请求」。
		if r.URL.Path == "/api/preferences" {
			atomic.AddInt32(&primaryHits, 1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer primary.Close()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: primary.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatalf("write ca: %v", err)
	}
	w, err := startControlSync(t.Context(), &ControlSyncOptions{
		Enabled:    true,
		Role:       controlsync.RoleEdge,
		InstanceID: "hasee",
		PrimaryURL: primary.URL,
		CAFile:     caPath,
		Token:      syncTestToken,
	}, nodeinfo.RoleControl, cfgDir, cfgDir, stores)
	if err != nil {
		t.Fatalf("startControlSync: %v", err)
	}
	var nextHit int32
	next := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&nextHit, 1)
		rw.WriteHeader(http.StatusOK)
	})
	h := w.wrapRoot(next)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/preferences", nil))
	if got := atomic.LoadInt32(&primaryHits); got != 1 {
		t.Fatalf("控制面写入没转发给主节点：primary hits = %d", got)
	}
	if got := atomic.LoadInt32(&nextHit); got != 0 {
		t.Fatalf("在线时控制面写入在本机执行了 %d 次", got)
	}

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/tasks", nil))
	if got := atomic.LoadInt32(&nextHit); got != 1 {
		t.Fatalf("数据面请求没留在本机：next hits = %d", got)
	}

	// 主节点不可达 → 本机离线模式：控制面写入落本地副本，不再转发。
	if err := w.service.SwitchLocal(t.Context()); err != nil {
		t.Fatalf("SwitchLocal: %v", err)
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/preferences", nil))
	if got := atomic.LoadInt32(&primaryHits); got != 1 {
		t.Fatalf("离线时仍在转发：primary hits = %d", got)
	}
	if got := atomic.LoadInt32(&nextHit); got != 2 {
		t.Fatalf("离线时控制面写入没落到本机：next hits = %d", got)
	}
}

func TestBlockedDomainCheckerFreezesOnlyConflictDomains(t *testing.T) {
	store, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	check := blockedDomainChecker(store)
	if check(controlsync.DomainPins) {
		t.Fatalf("没有冲突却冻结了 pins")
	}
	if _, err := store.InsertConflict(t.Context(), controlsync.Conflict{
		ID:     controlsync.PullConflictID(controlsync.DomainPins, "s1"),
		Domain: controlsync.DomainPins, Key: "s1",
		LocalHash: "sha256:local", RemoteHash: "sha256:remote",
	}); err != nil {
		t.Fatalf("InsertConflict: %v", err)
	}
	// 按域冻结：冲突域挡住，其它域照常写本地。
	if !check(controlsync.DomainPins) {
		t.Fatalf("冲突域没被冻结")
	}
	if check(controlsync.DomainPreferences) {
		t.Fatalf("无冲突的域被连带冻结")
	}
	// 查库失败按冻结处理：恢复期宁可让用户重试一次，也不放一条会和主节点分叉的写。
	_ = store.Close()
	if !check(controlsync.DomainPreferences) {
		t.Fatalf("查询失败时应 fail closed")
	}
}
