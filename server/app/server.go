package app

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/internal/codexsync"
	"mindfs/internal/deploy"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/config"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/nodes"
	"mindfs/server/internal/notifyscript"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/update"
	"mindfs/server/internal/webpush"
)

const staticDirEnvKey = "MINDFS_STATIC_DIR"

// taskConfigFromOptions 归一化任务派发默认值。未配置 = claude + haiku：
// 选 Agent 原本退回「探针顺序里第一个可用」，llmux 恢复后 codex 先可用，
// 新任务就整批落到了 codex（2026-11-20 事故）。显式配了 Agent 而没配模型时
// 模型留空，用该 Agent 自己的默认，不硬塞 Claude 模型。
func taskConfigFromOptions(opts StartOptions) taskConfig {
	agent := strings.TrimSpace(opts.TaskAgent)
	model := strings.TrimSpace(opts.TaskModel)
	if agent == "" {
		agent = "claude"
		if model == "" {
			model = mindfs.RoutineWorkerModel
		}
	}
	return taskConfig{Agent: agent, Model: canonicalModelForAgent(agent, model)}
}

// canonicalModelForAgent 只对 Claude 的家族短名（of/op/os/ok）归一成全名；
// 其他 agent 或第三方模型 id 原样保留。配置在启动时归一，避免短名进入
// 会话、router_events 与任务记录。
func canonicalModelForAgent(agent, model string) string {
	model = strings.TrimSpace(model)
	if model == "" || !strings.EqualFold(strings.TrimSpace(agent), "claude") {
		return model
	}
	return claude.CanonicalModel(model)
}

type RouterSelection = mindfs.RouterSelection
type RouterTuning = mindfs.RouterTuning

// routerConfigFromOptions 是 string -> mindfs.RouterConfig 的唯一转换点。
// 空 mode 等于 off：未配置 Router 的机器不会创建任何 Router 会话/后台任务。
func routerConfigFromOptions(opts StartOptions) mindfs.RouterConfig {
	roots := make(map[string]mindfs.RouterMode, len(opts.RouterRoots))
	for rootID, mode := range opts.RouterRoots {
		roots[rootID] = mindfs.RouterMode(mode)
	}
	routerAgent := strings.TrimSpace(opts.RouterAgent)
	if routerAgent == "" {
		routerAgent = "claude"
	}
	nodeID, nodeName := resolveNodeIdentity(opts)
	live := opts.RouterLiveTuning
	if read := live; read != nil {
		live = func() (RouterTuning, bool) {
			v, ok := read()
			if v.Agent == "" {
				v.Agent = "claude"
			}
			v.Model = canonicalModelForAgent(v.Agent, v.Model)
			return v, ok
		}
	}
	return mindfs.RouterConfig{
		Task:          opts.TaskRouterSelection,
		LiveTuning:    live,
		Mode:          mindfs.RouterMode(opts.RouterMode),
		Agent:         routerAgent,
		Model:         canonicalModelForAgent(routerAgent, opts.RouterModel),
		LocalNodeID:   nodeID,
		LocalNodeName: nodeName,
		Effort:        opts.RouterEffort,
		TurnTimeout:   opts.RouterTurnTimeout,
		IdleClose:     opts.RouterIdleClose,
		RootModes:     roots,
		Supervision: mindfs.RouterSupervisionConfig{
			Mode:              mindfs.RouterSupervisionMode(opts.RouterSupervisionMode),
			MaxRetriesPerNode: opts.RouterSupervisionMaxRetriesPerNode,
			MaxActionsPerRun:  opts.RouterSupervisionMaxActionsPerRun,
			MaxActionsPerHour: opts.RouterSupervisionMaxActionsPerHour,
			QuotaHold:         time.Duration(opts.RouterSupervisionQuotaHoldSeconds) * time.Second,
		},
	}.Normalized()
}

// newWaitAwareServer 构造 HTTP server，并让每个请求的上下文派生自一个可取消的
// BaseContext。长轮询端点会让 handler 阻塞十几秒；关停时只调 Shutdown 的话，
// 它要等这些 handler 自然结束，部署/重启就被拖慢。返回的 cancelWait 在 Shutdown
// 之前调用即可让在途请求立刻返回。
func newWaitAwareServer(addr string, handler http.Handler) (*http.Server, context.CancelFunc) {
	waitCtx, cancelWait := context.WithCancel(context.Background())
	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return waitCtx
		},
	}
	api.TrackLifecycleConnections(server)
	return server, cancelWait
}

// Start boots the HTTP/WS server.
func Start(ctx context.Context, addr string, opts StartOptions) error {
	agentConfig, err := agent.LoadConfigWithExtra(opts.AgentConfigPath)
	if err != nil {
		return err
	}
	executable, _ := os.Executable()
	updateSvc := update.NewService(deploy.ReleaseRepo, opts.Version, executable, opts.Args, 10*time.Minute)
	updateSvc.WithSources(opts.UpdateReleaseBase, opts.UpdateRawBase)
	updateSvc.Start(ctx)

	// 内嵌 Skill 套件在启动时物化到 <install>/skills（运行时上下文公布的
	// MINDFS_SKILLS_DIR）。版本戳一致就跳过；失败只降级，不阻塞节点启动。
	materializeBuiltInSkillsLogged(opts.Version)

	// 主页面登录/账户：只用于按账户分区，不参与 API 鉴权。
	authStore, err := auth.EnsureStore()
	if err != nil {
		log.Printf("[auth] init.error err=%v", err)
	}

	configDir, err := config.MindFSConfigDir()
	if err != nil {
		return err
	}
	stateDir := strings.TrimSpace(opts.Profile.StateDir)
	if stateDir == "" {
		stateDir = configDir
	}
	projectRouterDir := filepath.Join(stateDir, "project-router")
	projectMap, err := controlsync.NewProjectMapAt(projectRouterDir)
	if err != nil {
		return fmt.Errorf("project router map: %w", err)
	}
	projectOwnerIndex, err := controlsync.NewProjectOwnerIndexAt(projectRouterDir)
	if err != nil {
		return fmt.Errorf("project router owner index: %w", err)
	}
	webPushConfig, err := webpush.EnsureConfig(opts.WebPushEnabled)
	if err != nil {
		log.Printf("[webpush] config.error err=%v", err)
	}

	// 共享设置与资源：建一次，所有账户共用同一份实例
	sharedPrefs, prefsErr := preferences.NewStore()
	if prefsErr != nil {
		log.Printf("[preferences] init.error err=%v", prefsErr)
	}
	sharedNodes, err := nodes.NewStore()
	if err != nil {
		log.Printf("[nodes] init.error err=%v", err)
	}
	sharedWebPush := webpush.NewService(webPushConfig, webpush.NewStoreAt(configDir))
	if err := sharedWebPush.SetRelayURL(opts.WebPushRelayURL); err != nil {
		// 配置写错不该让节点起不来：本机推送照常，只是 worker 的通知到不了浏览器。
		log.Printf("[webpush] relay.config.error err=%v", err)
	} else if sharedWebPush.RelayEnabled() {
		// 启动日志里能直接看出这台机器会不会转发通知 —— 排查「worker 不提醒」时，
		// 第一件事就是确认它有没有中继地址。
		log.Printf("[webpush] relay.enabled url=%s", strings.TrimSpace(opts.WebPushRelayURL))
	}
	sharedWorkflows, err := mindfs.NewWorkflowStoreDefault()
	if err != nil {
		return err
	}
	// Worker 本地工作区与只读镜像与控制面库同目录、不同文件。只有控制面库
	// 进入 control-sync；这两个是数据面，永不导出/复制。
	sharedLocalWorkflows := mindfs.NewWorkflowStoreFile(configDir, "workflows.local.json")
	sharedMirrorWorkflows := mindfs.NewWorkflowStoreFile(configDir, "workflows.mirror.json")
	// worker 的发布/删除与目录拉取共用同一份 relay 客户端；拉取落点是只读镜像。
	relayClients := workflowRelayClientsFor(opts)
	var workflowRemote *mindfs.WorkflowRemotePuller
	if relayClients.remote != nil {
		workflowRemote = mindfs.NewWorkflowRemotePuller(relayClients.remote, sharedMirrorWorkflows, sharedWorkflows, mindfs.DefaultWorkflowCatalogTTL)
	}
	// 控制面同步：默认关闭（opts.ControlSync == nil / Enabled=false）。
	// 开启后 store 建不出来、配置不完整一律启动失败 —— 半份副本比没有副本更危险。
	if opts.ControlSync != nil {
		opts.ControlSync.BuildVersion = opts.Version
		// 账户绑定的 controller 身份跟节点表里的 NodeID 一致：换安装实例
		// （instance_id 变了）不等于换了 controller。
		nodeID, _ := resolveNodeIdentity(opts)
		opts.ControlSync.ControllerID = nodeID
	}
	controlSync, err := startControlSync(ctx, opts.ControlSync, effectiveNodeRole(opts), configDir, stateDir, controlSyncStores{
		auth:      authStore,
		prefs:     sharedPrefs,
		nodes:     sharedNodes,
		workflows: sharedWorkflows,
	})
	if err != nil {
		return err
	}
	// 边控端 relay：只有主节点侧（有 store、有 token）才会真的建起来。
	// 边控端自己不接受别人的隧道 —— 它拨出去的那条在 edgeside 装配。
	//
	// 变量用具体类型而不是接口：转发端（NewRelayHandler）与隧道端点要的能力面不同，
	// relayService 同时满足两者，取具体类型就不用在这里做一次转换。
	var controlSyncRelay *relayService
	if rs, err := startControlSyncRelay(controlSync, sharedNodes, opts.ControlSync); err != nil {
		return err
	} else if rs != nil {
		controlSyncRelay = rs
		// 现在挂进 wiring 而不是等 SetControlSync：每个账户的 HTTPHandler 是在
		// applyTo 里一次性拷贝这些字段的，wiring 之后被替换它就再也看不到 relay。
		controlSync.relay = rs
	}
	liveCompactDisableFile := opts.LiveCompactDisableFile
	liveCompactArchiveDir := opts.LiveCompactArchiveDir
	if liveCompactArchiveDir == "" {
		liveCompactArchiveDir = filepath.Join(configDir, "context")
	}
	if liveCompactDisableFile == "" {
		liveCompactDisableFile = filepath.Join(liveCompactArchiveDir, "DISABLED")
	}
	sharedPool := agent.NewPoolWithOptions(agentConfig, agent.PoolOptions{
		LiveCompactMode:                   opts.LiveCompactMode,
		LiveCompactKeepRounds:             opts.LiveCompactKeepRounds,
		LiveCompactKeepTailTokens:         opts.LiveCompactKeepTailTokens,
		LiveCompactMinBlockTokens:         opts.LiveCompactMinBlockTokens,
		LiveCompactMinBodyBytes:           opts.LiveCompactMinBodyBytes,
		LiveCompactMaxDriftMessages:       opts.LiveCompactMaxDriftMessages,
		LiveCompactRailTokens:             opts.LiveCompactRailTokens,
		LiveCompactMinFoldBytes:           opts.LiveCompactMinFoldBytes,
		LiveCompactMaxFoldBytes:           opts.LiveCompactMaxFoldBytes,
		LiveCompactLargeBlockTokens:       opts.LiveCompactLargeBlockTokens,
		LiveCompactDisableFile:            liveCompactDisableFile,
		LiveCompactArchiveDir:             liveCompactArchiveDir,
		LiveCompactPrefixGuard:            opts.LiveCompactPrefixGuard,
		LiveCompactPrefixUnsafeModels:     opts.LiveCompactPrefixUnsafeModels,
		LiveCompactColdFold:               opts.LiveCompactColdFold,
		LiveCompactColdRailTokens:         opts.LiveCompactColdRailTokens,
		LiveCompactCacheTTLSeconds:        opts.LiveCompactCacheTTLSeconds,
		LiveCompactNetSavingsTokens:       opts.LiveCompactNetSavingsTokens,
		LiveCompactBatchInterval:          opts.LiveCompactBatchInterval,
		LiveCompactWindowTokens:           opts.LiveCompactWindowTokens,
		LiveCompactFirstForward:           opts.LiveCompactFirstForward,
		LiveCompactFirstForwardMinBytes:   opts.LiveCompactFirstForwardMinBytes,
		LiveCompactFirstForwardMinSavings: opts.LiveCompactFirstForwardMinSavings,
		LiveCompactHarnesses:              opts.LiveCompactHarnesses,
	})
	sharedProber := agent.NewProber(&agentConfig, sharedPool, 5*time.Minute)
	sharedProber.Start(ctx)
	sharedPool.StartIdleReleaseLoop(ctx, func() time.Duration {
		hours := preferences.DefaultIdleSessionResourceReleaseHours
		if sharedPrefs != nil {
			hours = sharedPrefs.IdleSessionResourceReleaseHours()
		}
		return time.Duration(hours) * time.Hour
	})

	// 静默自动更新（D4）：只有安装包显式打开时才生效，且只在没有回合在跑时装。
	// 忙探针挂在共享 Pool 上 —— 与 repoint 掐进程用的是同一个判据（activeUses>0）。
	updateSvc.SetAutoInstall(opts.UpdateAutoInstall)
	updateSvc.SetBusyProbe(sharedPool.HasAnyActiveUse)
	if opts.UpdateAutoInstall {
		log.Printf("[update] auto_install.enabled — idle machines will install updates and restart")
	}

	// 外部通道先于工作区创建：每账户的 Kanban 实例在构建时就要拿到适配器，
	// 否则启动期建好的主账户永远发不出卡片。
	feishuChannel := newFeishuChannel(opts.Feishu, configDir)

	callers := agentgw.NewCallerRegistry()
	sessionListener := newSessionListener(callers)
	if sessionListener != nil {
		defer sessionListener.Close()
	}
	workspaces := newWorkspaceManager(ctx, sharedServices{
		workflowRelay:       relayClients.relay,
		workflowRemote:      workflowRemote,
		agentConfig:         agentConfig,
		update:              updateSvc,
		auth:                authStore,
		notify:              notifyscript.NewService(notifyscript.Config{Script: opts.NotifyScript}),
		prefs:               sharedPrefs,
		nodes:               sharedNodes,
		webPush:             sharedWebPush,
		workflows:           sharedWorkflows,
		localWorkflows:      sharedLocalWorkflows,
		mirrorWorkflows:     sharedMirrorWorkflows,
		pool:                sharedPool,
		prober:              sharedProber,
		writerGate:          mindfs.NewWriterGate(),
		routerConfig:        routerConfigFromOptions(opts),
		taskConfig:          taskConfigFromOptions(opts),
		hygiene:             sessionHygieneConfigFromOptions(opts.SessionHygiene),
		worktree:            opts.Worktree,
		sessionMaintenance:  opts.SessionMaintenance,
		parallelMainTree:    &opts.WorkflowParallelMainTree,
		parallelBranches:    &opts.WorkflowParallelBranches,
		parallelBranchLimit: &opts.WorkflowParallelBranchLimit,
		feishu:              feishuChannel,
		feishuRelay:         feishuRelayConfigFromOptions(opts),
		relayInstanceID:     relayInstanceID(opts.Relay),
		callerRegistry:      callers,
		agentPrimaryURL:     controlPlanePrimaryURL(opts, addr),
		agentCAFile:         controlPlaneCAFile(opts),
		sessionLinks:        opts.SessionLinks,
		projectMap:          projectMap,
		projectOwnerIndex:   projectOwnerIndex,
	})
	workspaces.SetBaseDir(filepath.Join(configDir, "users"))
	localAdmin := newLocalAdmin(configDir, addr, opts, stateDir, updateSvc, sharedPool.HasAnyActiveUse)
	workspaces.SetLocalAdmin(localAdmin, addr)
	workspaces.SetLocalLoopbackURL(localLoopbackBaseURL(addr, deploy.NormalizedPrefix(), opts.UseTLS))
	if opts.DispatchRemote != nil {
		nodeToken := ""
		if file := strings.TrimSpace(opts.DispatchRemote.NodeTokenFile); file != "" {
			if data, err := os.ReadFile(file); err != nil {
				log.Printf("[dispatch] node token file unreadable: %v", err)
			} else {
				nodeToken = strings.TrimSpace(string(data))
			}
		}
		workspaces.SetDispatchRemote(opts.DispatchRemote.Enabled, nodeToken)
	}
	role := effectiveNodeRole(opts)
	nodeID, nodeName := resolveNodeIdentity(opts)
	workspaces.SetRole(role)
	workspaces.SetNodeIdentity(nodeID, nodeName)
	if feishuChannel != nil {
		if err := prepareFeishuChannel(feishuChannel, opts.Feishu, FeishuIntakeDeps{
			ConfigDir: configDir,
			NodeID:    opts.FeishuNodeID,
			Nodes:     sharedNodes,
			Workspace: workspaces,
		}); err != nil {
			// 入站装配失败不能杀掉进程：M1 的卡片出口与首页仍照常可用。
			log.Printf("[feishu] 入站装配失败，M2 不启用: %v", err)
		}
		feishuChannel.SetAnswerHandler(newFeishuAnswerRelay(workspaces))
		feishuChannel.Start(ctx)
	}

	// 主账户先建一次：启动期就把配置问题暴露出来，而不是等第一个请求 500。
	// Role/NodeIdentity/LocalLoopbackURL 已在上方注入，确保主账户与共享 agent
	// pool 的 MINDFS_NODE / MINDFS_ADDR 一开始就是完整值。
	primary, err := workspaces.Workspace("")
	if err != nil {
		return err
	}
	// 上游的 mindfs.Start(ctx) 走并发调度器，本地已删（AGENTS.md 事实 13：无并发调度），
	// 看板实例由每账户 AppContext 惰性构建（app/workspace.go）。
	localCLIToken, err := ensureEndpointChannel(addr, deploy.NormalizedPrefix(), nodeName, opts.UseTLS, terminalChannel(callers, authStore.PrimaryUserID(), nodeName))
	if err != nil {
		return err
	}
	// 运行节点不注入静态目录：serveStaticAsset 首行 staticDir == "" 的守卫
	// 就此关闭前端服务，不需要额外的开关。
	staticDir := ""
	if role.Capabilities().ServesUI {
		staticDir = resolveStaticDir()
	}
	workspaces.SetHandlerDefaults(staticDir, func() string { return localCLIToken })
	workspaces.SetControlSync(controlSync)
	workspaces.startSessionWakeRecovery(ctx)
	// 前端版本在运行期可变：边缘镜像到新构建后立刻出那一版，不需要重启进程
	// （用户的要求是「在线无感更新」，重启才生效就不叫无感了）。
	applyUIMirrorStaticDir(workspaces, controlSync)
	if controlSync != nil {
		// 后台循环：主节点兜底采集；边缘另有探活、追平、交接与推送。
		go controlSync.runtime.Run(ctx)
	}

	httpRoutes, channelRoutes := workspaces.httpRoutes(opts.Version)
	if err := httpRoutes.Initialize(workspaces.PrimaryUserID()); err != nil {
		return err
	}
	defer serveSessionListener(sessionListener, callers, channelRoutes)()
	wsRoutes := api.NewScopedRouter(workspaces, func(appCtx *api.AppContext) http.Handler {
		return &api.WSHandler{AppContext: appCtx}
	})

	mux := http.NewServeMux()
	inner := http.NewServeMux()
	// WithRawAccountPath 必须在 ScopedRouter 之前：账户段要在派发时就定下来。
	inner.Handle("/", api.WithRawAccountPath(httpRoutes))
	inner.Handle("/ws", wsRoutes)
	// 边控端 relay：/relay/<edge-name>/... 在这里被接住并转发进隧道。
	//
	// 必须是嵌在后端的一条真实路由，不能交给 nginx：后端在部署前缀之后接管了
	// 整个 origin（下面那行 mux.Handle("/", ...)），nginx 无法在同一个 origin
	// 下把 /mindfs/relay/* 切给另一个上游而不破坏其余路径。
	if controlSyncRelay != nil {
		inner.Handle("/relay/", api.NewRelayHandler(controlSyncRelay))
	}
	var root http.Handler = inner
	if controlSync != nil {
		root = controlSync.wrapRoot(inner)
	}
	mux.Handle("/", api.StripDeployPrefix(deploy.NormalizedPrefix(), root))

	handler := api.LoggingMiddleware(mux)

	// 边控端 relay 隧道：主动拨向主控，拨通后整台机器的 HTTP 面就挂在
	// 主控的 /relay/<name>/ 下面，别的设备不需要能直连这台机器。
	//
	// 交给隧道的是**剥掉部署前缀之后**的 root：主控转发进来时已经把
	// /mindfs/relay/<name> 换成了 /<rest>，再套一层 StripDeployPrefix 只会 404。
	// 它必须经过 wrapRoot —— 边缘在线时控制面请求照旧转发给主控，数据面
	// （会话/文件/agent）才落在本机，和本机浏览器访问走的是同一条路。
	//
	// 失败只记日志不返回错误：这台机器本地仍然可用，只是别的设备暂时连不上它。
	// 远程角色切换：目标节点按角色选本机有效 profile 并激活。本地管理面只接受
	// 回环请求，不能经 relay 代理，所以走控制通道指令；回调在隧道客户端 goroutine 里执行。
	if _, err := startRelayTunnel(ctx, opts.Relay, api.LoggingMiddleware(root), func(cmd controlsync.Command) controlsync.CommandResult {
		return remoteRoleCommand(localAdmin, cmd)
	}); err != nil {
		log.Printf("[relay] tunnel client disabled: %v", err)
	}
	// worker 没有前端；用同一份 relay 凭据轮询主控，发现指定自己继任时自动接受交接。
	go startTransferPoller(ctx, localAdmin)

	server, cancelWait := newWaitAwareServer(addr, handler)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if opts.OnReady != nil {
		opts.OnReady()
	}

	go func() {
		<-ctx.Done()
		if primary.Prober != nil {
			primary.Prober.Stop()
		}
		if primary.Agents != nil {
			primary.Agents.CloseAll()
		}
		// 先取消请求上下文：长等待端点立刻返回，Shutdown 不必等它们超时。
		cancelWait()
		server.Shutdown(context.Background())
	}()

	if err := initializeCodexProfileSelection(sharedPrefs); err != nil {
		log.Printf("[codexsync] active_profile.init.error err=%v", err)
	}
	// 同步可以按节点关闭（config.json 的 agent_config_sync.enabled=false）：
	// 关闭后不轮询、不提交、不推送，配置读取与备份不受影响。
	if opts.AgentConfigSyncEnabled != nil && !*opts.AgentConfigSyncEnabled {
		codexsync.Disable()
	}
	if opts.UseTLS {
		return server.ServeTLS(listener, opts.CertFile, opts.KeyFile)
	}
	// TLS 直连路径沿用改造前的行为（不启动后台同步），只在明文路径起轮询。
	if opts.AgentConfigSyncEnabled == nil || *opts.AgentConfigSyncEnabled {
		codexsync.StartRunner(ctx, 5*time.Minute)
	}
	return server.Serve(listener)
}
