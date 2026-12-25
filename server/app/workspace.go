package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/channels/feishu"
	"mindfs/server/internal/config"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/githubimport"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/nodes"
	"mindfs/server/internal/notifyscript"
	"mindfs/server/internal/pins"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/scheduled"
	"mindfs/server/internal/update"
	"mindfs/server/internal/webpush"
)

// sharedServices 是进程级共享、不随账户变化的部分。
//
// 共享用**同一份实例**，不是"同一份文件两份实例"：对带调度/后台循环的服务，
// 后者会让同一个任务被跑两次。
//
// 按账户分的只有三样：项目列表（registry）、项目工作状态（meta：会话/任务/上传/文件批注）、
// 以及按本账户项目调度的看板与定时任务服务实例。
type sharedServices struct {
	agentConfig agent.Config
	update      *update.Service
	auth        *auth.Store
	notify      *notifyscript.Service

	// 共享设置与资源
	prefs     *preferences.Store
	nodes     *nodes.Store
	webPush   *webpush.Service
	workflows *kanban.WorkflowStore
	// localWorkflows / mirrorWorkflows are the worker data-plane stores in the
	// same config dir. They are never registered with control-sync: local drafts
	// and pulled mirrors must not leak into export, replica apply or capture.
	localWorkflows  *kanban.WorkflowStore
	mirrorWorkflows *kanban.WorkflowStore
	pool            *agent.Pool
	prober          *agent.Prober
	// writerGate 是 D15 的 app 级共享物理工作树写互斥。每账户的 Kanban Service
	// 各有一个实例，但必须拿到**同一个** gate，否则两个账户同时命中同一物理
	// worktree 时互斥失效。只覆盖本进程；跨进程不宣称 durable。
	writerGate *kanban.WriterGate
	// routerConfig 是节点本地 Task Router 配置；mode=off（默认）时不创建任何
	// Router 会话，行为与改造前完全一致。
	routerConfig kanban.RouterConfig
	// taskConfig 是新任务派发的默认 Agent/模型（节点本地）。每账户的
	// AppContext 必须拿到同一份值。
	taskConfig taskConfig
	// parallelMainTree 是共享主树并行开关（nil = 默认开启）。每账户的 Kanban
	// 实例必须拿到同一个值。
	parallelMainTree *bool
	// parallelBranches 是同一轮 Run 内只读分支并发开关（nil/false = 关闭）。
	// 每账户的 Kanban 实例必须拿到同一个值。
	parallelBranches *bool
	// parallelBranchLimit 是只读分支并发上限（nil = 默认值，0 = 不额外限流）。
	// 每账户的 Kanban 实例必须拿到同一个值。
	parallelBranchLimit *int
	// feishu 是外部通道（nil = 未配置）。整个进程一份：卡片状态与点击监听都只有
	// 一份，账户靠卡片里的 AccountID 区分。
	feishu *feishu.Service
	// feishuRelay 是根级中继配置：worker 用它把卡片交给主控，也用它校验主控
	// 转来的点击。进程级一份，不能放进按账户构建的 AppContext。
	feishuRelay feishuRelayConfig
	// relayInstanceID 是 worker/edge 在 relay  enroll 时获得的实例名。没有
	// control_sync 身份的节点靠它在 /health 里自报身份，远端才知道能不能按
	// relay 实例下发角色切换等控制指令。
	relayInstanceID string
	// workflowRelay 只有 worker 非空：本地草稿的发布/删除经 relay 送到主控。
	// 与 feishuRelay 一样是进程级一份，不能放进按账户构建的 AppContext。
	workflowRelay api.WorkflowRelayClient
	// workflowRemote 只有 worker 非空：解析/列表 miss 时按需拉取主控目录。
	workflowRemote *kanban.WorkflowRemotePuller
	// hygiene 是补全默认值后的会话卫生策略；每账户用自己的 tracker 实例
	// （作用域键含 session key，账户之间不共享状态）。
	hygiene            usecase.HygieneConfig
	worktree           WorktreeOptions
	sessionMaintenance SessionMaintenanceOptions

	// callerRegistry 把本机 harness 的 caller token 解析成身份；进程级一份，
	// 让同一账号下的并发会话互不串号。
	callerRegistry *agentgw.CallerRegistry
	// agentPrimaryURL 是 Agent 网关出口要打的权威控制面地址；controller 指向
	// 本机，worker/edge 指向主控。
	agentPrimaryURL string
	// agentCAFile 是控制面自签/内网 CA（可选）。
	agentCAFile        string
	projectMap         *controlsync.ProjectMap
	projectOwnerIndex  *controlsync.ProjectOwnerIndex
	projectPrimaryLink kanban.ProjectPrimaryLink
}

func (s sharedServices) parallelMainTreeEnabled() bool {
	return s.parallelMainTree == nil || *s.parallelMainTree
}

func (s sharedServices) parallelBranchesEnabled() bool {
	return s.parallelBranches != nil && *s.parallelBranches
}

type workspaceEntry struct {
	once  sync.Once
	value *api.AppContext
	err   error
}

// workspaceManager 按账户惰性构建并缓存 AppContext。
//
// **共享范围**（用户 2026-09-17 定）：只有「加载的项目」和「项目里的会话」按账户分，
// 其余（偏好/节点/订阅/提示词/工作流库/agent 配置/agent 进程池）全部共享同一份实例。
//
//   - 项目列表：主账户 <cfg>/registry.json；其余 <cfg>/users/<id>/registry.json
//   - 项目工作状态（meta：会话库/任务库/上传/文件批注）：
//     主账户沿用项目内 .mindfs/ 或 ~/.mindfs/<rootID>；其余 <cfg>/users/<id>/meta/<rootID>
//   - 其余一律指向共享实例，因此两个账户改偏好/加节点/装订阅是同一份
//
// 为什么不把 meta 也共享、只拆出会话：任务库共享后两个账户各有一个调度实例读同一份文件，
// 同一个定时任务会跑两次；而 scheduled 执行时要用 registry.GetSessionManager 跑本账户的会话，
// 共享实例说不清该用谁的会话。所以项目工作状态整块按账户分。
type workspaceManager struct {
	ctx       context.Context
	baseDir   string // <cfg>/users
	staticDir string
	// staticDirProvider 让边缘在运行期换前端版本（镜像切换），nil = 只认 staticDir。
	staticDirProvider func() string
	// role 决定这台机器提不提供控制面（见 internal/nodeinfo）。零值 "" 视为 control。
	role nodeinfo.Role
	// nodeID/nodeName 是本机身份（主控 home/主控，边缘取 instance_id）。
	// nodeID 是前端 scope 键的一部分，不能是空字符串以外的占位值。
	nodeID   string
	nodeName string

	shared sharedServices

	cliToken func() string
	// controlSync 是进程级的控制面同步能力；nil = 未启用（handler 不注册端点）。
	controlSync *controlSyncWiring
	// localAdmin 是进程级本地管理面；只注入到本机 handler，不进控制面同步。
	localAdmin       api.LocalAdmin
	localListenAddr  string
	localLoopbackURL string

	// dispatchRemoteEnabled / dispatchNodeToken 来自 dispatch.remote 配置，
	// 同时用于目标端鉴权和发起端附带的节点链路令牌。
	dispatchRemoteEnabled bool
	dispatchNodeToken     string

	mu      sync.Mutex
	entries map[string]*workspaceEntry
}

func newWorkspaceManager(ctx context.Context, shared sharedServices) *workspaceManager {
	return &workspaceManager{
		ctx:     ctx,
		shared:  shared,
		entries: map[string]*workspaceEntry{},
	}
}

// SetBaseDir 设定非主账户的数据根（<cfg>/users）。
func (m *workspaceManager) SetBaseDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.baseDir = strings.TrimSpace(dir)
}

// SetHandlerDefaults 供 handler 构建时读取（静态资源目录、CLI token）。
func (m *workspaceManager) SetHandlerDefaults(staticDir string, cliToken func() string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staticDir = staticDir
	m.cliToken = cliToken
}

// SetLocalAdmin 注入本机管理面。必须在首个 workspace（主账户）构建前调用；
// 与账户无关，所有账户共用同一份实现。
func (m *workspaceManager) SetLocalAdmin(admin api.LocalAdmin, listenAddr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.localAdmin = admin
	m.localListenAddr = strings.TrimSpace(listenAddr)
}

// SetLocalLoopbackURL 记录给受管 harness 公布的回环基址（含 scheme 与部署前缀）。
func (m *workspaceManager) SetLocalLoopbackURL(baseURL string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.localLoopbackURL = strings.TrimSpace(baseURL)
}

// SetStaticDirProvider 设定「当前该用哪一版前端」。返回空时回落到 staticDir。
//
// 单独一个 setter 而不是塞进 SetHandlerDefaults：前端镜像只有边缘才有，
// 主节点与未启用同步的机器不该被迫知道这个概念。
func (m *workspaceManager) SetStaticDirProvider(provider func() string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staticDirProvider = provider
}

// SetRole 设定节点角色。必须在 StartHandlerDefaults 之前调。
func (m *workspaceManager) SetRole(role nodeinfo.Role) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.role = role
}

// SetNodeIdentity 设定本机身份。空值保留空字符串，由 handler 侧归一成缺省。
func (m *workspaceManager) SetNodeIdentity(id, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeID = strings.TrimSpace(id)
	m.nodeName = strings.TrimSpace(name)
}

// SetControlSync 挂上控制面同步能力（nil = 未启用）。必须在处理请求前调。
func (m *workspaceManager) SetControlSync(w *controlSyncWiring) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.controlSync = w
}

// controlSyncWiringOf 读取当前同步能力，返回副本（wiring 建好后不再变动）。
func (m *workspaceManager) controlSyncWiringOf() *controlSyncWiring {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.controlSync
}

// Role 返回节点角色；零值归一成 controller，默认等于改造前的行为。
func (m *workspaceManager) Role() nodeinfo.Role {
	if m == nil {
		return nodeinfo.RoleController
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return nodeinfo.Normalize(string(m.role))
}

func (m *workspaceManager) handlerDefaults() (string, func() string, func() string, nodeinfo.Role) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.staticDir, m.staticDirProvider, m.cliToken, nodeinfo.Normalize(string(m.role))
}

func (m *workspaceManager) localAdminDefaults() (api.LocalAdmin, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.localAdmin, m.localListenAddr
}

func (m *workspaceManager) localLoopbackBase() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.localLoopbackURL != "" {
		return m.localLoopbackURL
	}
	return localLoopbackBaseURL(m.localListenAddr, "", false)
}

// NodeIdentity 返回本机 id/name。空值只该出现在「还没调 SetNodeIdentity 就建 handler」
// 的测试路径上；生产由 app.Start 统一补齐（见 resolveNodeIdentity）。
func (m *workspaceManager) NodeIdentity() (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nodeID, m.nodeName
}

// PrimaryUserID 是存量数据的归属账户。
func (m *workspaceManager) PrimaryUserID() string {
	if m == nil || m.shared.auth == nil {
		return ""
	}
	return m.shared.auth.PrimaryUserID()
}

// Workspace 返回账户的工作区。userID 为空表示主账户。
func (m *workspaceManager) Workspace(userID string) (*api.AppContext, error) {
	if m == nil {
		return nil, errors.New("workspaces not configured")
	}
	if m.shared.auth == nil {
		return nil, errors.New("账户表未配置")
	}
	id := strings.TrimSpace(userID)
	if id == "" {
		id = m.shared.auth.PrimaryUserID()
	}
	if id == "" {
		return nil, errors.New("账户表为空")
	}
	// 客户端可能给的是**用户名**（跨机器时唯一能对齐的东西，见 auth.Store.Resolve）。
	// 解析成本机 id；解析不到分两种情况，处理相反：
	//
	//   ① 本机有它的数据目录，却不登记在账户表里 —— 这台机器上**账户被删了**。
	//      前端靠 404 unknown_user 把用户送回登录页（api.ts handleAccountGone），
	//      所以要继续回 404，否则账户删掉后整页只剩空白、还退不出去。
	//   ② 本机既没登记、也没目录 —— 纯粹是**别的机器**的账户。
	//      control：账户只是可见性设置，给一份空工作区即可。
	//      worker（方案 B）：没有账户表，从用户名派生确定性 id，按需建目录。
	if resolved := m.shared.auth.Resolve(id); resolved != "" {
		id = resolved
	} else if m.Role().IsWorker() {
		// 方案 B：worker 没有账户表，从用户名派生 id（跨机器稳定）。
		id = auth.DeriveAccountID(id)
	} else if m.knownAccountDirExists(id) {
		return nil, fmt.Errorf("%w: %s", api.ErrUnknownUser, id)
	} else {
		// 陌生 user=：**不构建工作区**（build 会 MkdirAll、起调度 goroutine，
		// 而 user= 由客户端自由填写，随便造值就能既占内存又建目录）。
		// 直接回一个空工作区，只读、不入 entries 缓存。
		return m.emptyWorkspace()
	}

	m.mu.Lock()
	entry, ok := m.entries[id]
	if !ok {
		entry = &workspaceEntry{}
		m.entries[id] = entry
	}
	m.mu.Unlock()

	entry.once.Do(func() {
		entry.value, entry.err = m.build(id)
	})
	return entry.value, entry.err
}

// knownAccountDirExists 判断某个未登记在账户表里的 id 是否已经有数据目录。
// 有目录 = 这台机器上确实存在过这个账户的数据（例如账户表被重建过），
// 那就按正常账户伺候；没有 = 纯属陌生人，给空工作区即可。
func (m *workspaceManager) knownAccountDirExists(id string) bool {
	base := strings.TrimSpace(m.baseDir)
	if base == "" || !validAccountID(id) {
		return false
	}
	info, err := os.Stat(filepath.Join(base, id))
	return err == nil && info.IsDir()
}

// validAccountID 限定可用于拼路径的账户 id 字符集：字母数字、下划线、连字符、点，
// 且不能是 `.`/`..`。既覆盖 `u_xxxx` 与常见用户名，又挡住路径穿越。
func validAccountID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.':
		default:
			return false
		}
	}
	return true
}

// emptyWorkspace 给「这台机器根本没有这个账户」的请求一份只读的空工作区。
//
// 刻意**不**走 build：build 会 MkdirAll 账户目录并为看板/定时任务起 goroutine，
// 而 user= 是客户端自由填的——随便造值就能顺手建目录、占内存。
//
// 但**必须把共享服务挂上**：只给 Dirs 的话，凡是依赖 Kanban/Scheduled/Agents 的端点
// 都会回 "kanban service not configured" 这类**配置错误**，而正确的语义是「这个账户没有数据」。
// 实测踩过：登录后看板直接报错。共享服务是同一份实例（无额外 goroutine），
// Kanban/Scheduled/GitHub 的构造函数本身也不起后台循环——不起 Start/Schedule 就没有副作用，
// 而空注册表下本来也没有 root 可调度。
// 方案 B（已实现）：worker 没有账户表，从用户名派生确定性 id（auth.DeriveAccountID），
// 首次写入时按需建目录。账户 id 跨机器稳定，worker 上反复解析同一个用户名结果一致。
//
// 这个空工作区只给 **control** 用：control 上陌生 user= 仍回空工作区（只读、不入缓存），
// 因为 control 有账户表，账户删除后要能把用户送回登录页。worker 走 Workspace() 里的
// 派生分支，不再经过这里。
//
// 详见 docs/multi-node-control-plane.md「方案 B：worker 没有账户表」。
func (m *workspaceManager) emptyWorkspace() (*api.AppContext, error) {
	registry := fs.NewRegistryAt("", "")
	services := &api.AppContext{
		Dirs:    registry,
		Prefs:   m.shared.prefs,
		Nodes:   m.shared.nodes,
		Agents:  m.shared.pool,
		Prober:  m.shared.prober,
		Update:  m.shared.update,
		Auth:    m.shared.auth,
		Notify:  m.shared.notify,
		WebPush: m.shared.webPush,

		TaskAgent: m.shared.taskConfig.Agent,
		TaskModel: m.shared.taskConfig.Model,
	}
	// 空工作区也要有置顶表：这个账户 id 解析不到（跨机器带过来的用户名对方没有），
	// 语义是回落到对方主账户 —— 那主账户的置顶就该看得见，不能因为「没有数据目录」
	// 就返回 nil 让前端把所有置顶显示成未置顶。
	// 与 build() 用同一个配置目录口径（主账户 = <config-dir>）。
	if dir, err := config.MindFSConfigDir(); err == nil {
		if pinStore, pinErr := pins.NewStoreAt(dir); pinErr == nil {
			services.Pins = pinStore
		} else {
			log.Printf("[pins] empty-workspace.init.error err=%v", pinErr)
		}
	}
	services.Scheduled = scheduled.NewService(services)
	services.Kanban = kanban.NewService(services)
	if pool := services.GetAgentPool(); pool != nil {
		services.Kanban.WorkerRevoker = pool
	}
	services.Scheduled.SetWorkflowRunner(services)
	// 空工作区同样要能广播对话式活动事件（Task 7）；hub 每账户独立。
	services.Kanban.SetActivityBroadcaster(api.NewTaskActivityBroadcaster(services))
	services.Kanban.SetTaskMessageBroadcaster(api.NewTaskMessageBroadcaster(services))
	services.Kanban.SetRunner(services)
	services.Kanban.SetWorkflowNodeRunner(services)
	services.Kanban.SetWorkflowCommentSender(services)
	services.Kanban.SetWriterGate(m.shared.writerGate)
	services.Kanban.SetParallelMainTree(m.shared.parallelMainTreeEnabled())
	services.Kanban.SetParallelBranches(m.shared.parallelBranchesEnabled())
	if limit, ok := m.shared.parallelBranchLimitValue(); ok {
		services.Kanban.SetParallelBranchLimit(limit)
	}
	services.Kanban.SetRouterConfig(m.shared.routerConfig)
	// 自动选择 workflow 与 Router 共用 agent/model；未配置 agent 时保持旧回退。
	services.Kanban.SetWorkflowLLM(api.NewWorkflowLLMClient(services, m.shared.routerConfig.Agent, m.shared.routerConfig.Model))
	// 执行节点只写自然语言；结果转换（outcome/summary）由 Router 模型完成。
	services.SetWorkflowOutputLLM(api.NewWorkflowLLMClient(services, m.shared.routerConfig.Agent, m.shared.routerConfig.Model))
	// 结算结果压缩（task #87）：同一套便宜 agent/model，把节点原文压成一段短总结。
	services.Kanban.SetSummaryCompressor(api.NewWorkflowSummaryCompressor(services, m.shared.routerConfig.Agent, m.shared.routerConfig.Model))
	services.Kanban.SetRouterAgent(services)
	services.Kanban.SetNodeQuestionDeliverer(services)
	services.Kanban.SetRouterBroadcaster(api.NewTaskRouterDecisionBroadcaster(services))
	services.WireFinishTeardown(services.Kanban)
	services.WireSessionRunningProbe(services.Kanban)
	services.WireFoldUsageReader(services.Kanban)
	githubImportSvc, err := githubimport.NewService(services)
	if err != nil {
		return nil, err
	}
	services.GitHub = githubImportSvc
	return services, nil
}

// NewHTTPHandler 为账户构建 HTTP handler（供 api.ScopedRouter 使用）。
func (m *workspaceManager) NewHTTPHandler(ctx *api.AppContext, version string) *api.HTTPHandler {
	staticDir, staticDirProvider, _, role := m.handlerDefaults()
	localAdmin, localListenAddr := m.localAdminDefaults()
	nodeID, nodeName := m.NodeIdentity()
	dispatchEnabled, dispatchToken := m.dispatchRemoteDefaults()
	handler := &api.HTTPHandler{
		ApprovalPrimaryURL: m.shared.agentPrimaryURL,

		AppContext:        ctx,
		StaticDir:         staticDir,
		StaticDirProvider: staticDirProvider,
		Version:           version,
		NodeRole:          role,
		NodeID:            nodeID,
		NodeName:          nodeName,
		FeishuRelayToken:  m.shared.feishuRelay.Token,
		FeishuNodeID:      m.shared.feishuRelay.NodeID,
		WorkflowLLM:       api.NewWorkflowLLMClient(ctx, m.shared.routerConfig.Agent, m.shared.routerConfig.Model),
		LocalAdmin:        localAdmin,
		LocalListenAddr:   localListenAddr,
	}
	handler.DispatchRemoteEnabled = dispatchEnabled
	handler.DispatchNodeToken = dispatchToken
	handler.DispatchJobs = newDispatchJobs(ctx)
	handler.CallerRegistry = m.shared.callerRegistry
	if handler.CallerRegistry == nil {
		handler.CallerRegistry = agentgw.NewCallerRegistry()
	}
	if router, err := m.newAgentRouter(ctx, handler); err != nil {
		log.Printf("[agentgw] router unavailable: %v", err)
	} else {
		handler.AgentRouter = router
	}
	if ctx != nil {
		wireLifecycleAuthority(handler, m.shared, ctx.Kanban)
	}
	m.controlSyncWiringOf().applyTo(handler)
	if strings.TrimSpace(handler.InstanceID) == "" {
		handler.InstanceID = m.shared.relayInstanceID
	}
	return handler
}
