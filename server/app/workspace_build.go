package app

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/config"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/githubimport"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/pins"
	"mindfs/server/internal/scheduled"
)

// workflowNodeCanceller binds the root whose session manager must receive the
// cancel. RunflowNode itself carries no root id, while CancelSessionTurn needs one.
type workflowNodeCanceller struct {
	rootID string
	svc    *api.AppContext
}

func (c workflowNodeCanceller) CancelWorkflowNode(ctx context.Context, runflowNode kanban.RunflowNode) error {
	return c.svc.CancelWorkflowNode(ctx, c.rootID, runflowNode)
}

// workflowNodeTerminator 关掉节点专开的会话。与 canceller 的分工：canceller 打断
// 当前回合（进程继续活着），terminator 收会话并由 agent 池杀整棵进程树。
type workflowNodeTerminator struct {
	rootID string
	svc    *api.AppContext
}

var _ kanban.WorkflowNodeTerminator = workflowNodeTerminator{}

func (t workflowNodeTerminator) TerminateWorkflowNode(ctx context.Context, runflowNode kanban.RunflowNode) error {
	key := strings.TrimSpace(runflowNode.SessionKey)
	if key == "" {
		return nil
	}
	uc := &usecase.Service{Registry: t.svc}
	_, err := uc.CloseSession(ctx, usecase.CloseSessionInput{RootID: t.rootID, Key: key})
	return err
}

// repointSessionService 是 usecase.Service.RepointSession 的最小切片，
// 让 app 测试能注入桩而无需构造真实 Service。
type repointSessionService interface {
	RepointSession(ctx context.Context, in usecase.RepointSessionInput) (usecase.RepointSessionOutput, error)
}

// kanbanSessionRepointer 让 Kanban 复用 usecase 的 repoint：参数与副作用都留在
// usecase，Kanban 侧只拿到一个 error，由 Router 的 coordinate 链路决定状态。
type kanbanSessionRepointer struct {
	svc repointSessionService
}

var _ kanban.ActivitySessionRepointer = kanbanSessionRepointer{}

func (a kanbanSessionRepointer) RepointSessionForRouter(ctx context.Context, in kanban.SessionRepointInput) error {
	_, err := a.svc.RepointSession(ctx, usecase.RepointSessionInput{
		RootID:     in.RootID,
		Key:        in.SessionKey,
		TargetPath: in.TargetPath,
	})
	// 「会话已在目标目录」是 no-op：目标已达成，router 不该把它当成失败决策
	// （task 185 的 10:22 失败决策就是这条错误把自救回合打成 failed）。
	if errors.Is(err, usecase.ErrSessionAlreadyInTargetDir) {
		return nil
	}
	return err
}

// workspaceBuildTestSeam 是真实工作区装配的单测注入点；生产保持零值。
// 只有同包测试用它注入假 Router Agent 与项目主对话只读授权。
type workspaceBuildSeam struct {
	routerAgent func(*api.AppContext) kanban.RouterAgent
	readGrant   func(*api.AppContext) *kanban.ProjectDialogReadGrant
}

var workspaceBuildTestSeam workspaceBuildSeam

func (m *workspaceManager) build(userID string) (*api.AppContext, error) {
	primary := userID == m.PrimaryUserID()

	accountDir := ""
	metaRoot := ""
	if !primary {
		if strings.TrimSpace(m.baseDir) == "" {
			return nil, errors.New("账户数据根未配置")
		}
		accountDir = filepath.Join(m.baseDir, userID)
		metaRoot = filepath.Join(accountDir, "meta")
	}

	configDir := accountDir
	if configDir == "" {
		dir, err := config.MindFSConfigDir()
		if err != nil {
			return nil, err
		}
		configDir = dir
	}
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return nil, err
	}

	// 项目列表按账户分（各看各的项目），其余设置一律共享。
	// 共享用同一份实例而不是"同一份文件两份实例"——后者对调度类服务会双跑同一个任务。
	registryPath := filepath.Join(configDir, "registry.json")
	if accountDir != "" {
		registryPath = filepath.Join(accountDir, "registry.json")
	}
	registry := fs.NewRegistryAt(registryPath, metaRoot)
	if err := registry.Load(); err != nil {
		return nil, err
	}
	prefs := m.shared.prefs

	// 置顶表**每账户一份**（与偏好的共享相反）：置顶是「这个账户顶哪些会话/项目」，
	// 跨账户共享会让你的置顶出现在别人的会话栏里。
	//
	// 落在 configDir —— 那是本账户的目录，主账户就是 <config-dir>/、其余账户是
	// <config-dir>/users/<id>/。不用账户 id 当文件名：账户表每台机器各自生成
	// id，同一个账户在两台机器上会落到不同路径，那正是这次要消灭的漂移。
	pinStore, err := pins.NewStoreAt(configDir)
	if err != nil {
		// 读不了置顶表不该让整个账户打不开：降级成空表，用户重新点一次置顶就有了。
		// （NewStoreAt 内部已把「文件坏掉」降级成空表，这里只兜住路径类错误。）
		log.Printf("[pins] init.error account=%s err=%v", userID, err)
		pinStore = nil
	} else if pinStore.NeedsLegacySeed() {
		// 一次性回填：项目置顶原本住在**共享**偏好里，那是它跨账户泄漏的地方。
		// 只在本账户还没有置顶文件时搬一次，搬完就由该文件自己说话 ——
		// 否则用户在这里取消掉的置顶，会被共享偏好里的旧值在下次启动时搬回来。
		//
		// 主账户回填的是它自己那一份历史值；其余账户搬的是同一份共享值，
		// 也就是它们此前本来就能看到的那份 —— 不扩大可见范围，只是把它落成
		// 各账户自己的文件，从此互不影响。
		if err := pinStore.SeedProjects(prefs.SessionProjectPins()); err != nil {
			log.Printf("[pins] seed.error account=%s err=%v", userID, err)
		}
	}

	services := &api.AppContext{
		Dirs:       registry,
		Prefs:      prefs,
		Pins:       pinStore,
		Nodes:      m.shared.nodes,
		Agents:     m.shared.pool,
		Prober:     m.shared.prober,
		AccountDir: configDir,
		Update:     m.shared.update,
		Auth:       m.shared.auth,
		Notify:     m.shared.notify,
		WebPush:    m.shared.webPush,

		TaskAgent: m.shared.taskConfig.Agent,
		TaskModel: m.shared.taskConfig.Model,
		Hygiene:   usecase.NewHygieneTrackerAt(configDir, m.shared.hygiene),
	}
	services.Scheduled = scheduled.NewService(services)
	if err := normalizeRegisteredForkSessions(m.ctx, services); err != nil {
		return nil, err
	}
	services.Scheduled.Start(m.ctx)

	// 看板与定时任务必须每账户一个实例：它们按「本账户的项目」调度，
	// 并在执行时用本账户的 session manager 跑（scheduled/tasks.go 用 registry.GetSessionManager）。
	// 共享实例会让同一个任务被两边各跑一次。
	services.Kanban = newWorkspaceKanban(services)
	// Router 的无损会话维护与改目录都走 usecase.Service；AppContext 只提供 Registry。
	repointer := &usecase.Service{Registry: services}
	services.Kanban.SetSessionMaintainer(repointer)
	services.Kanban.SetSessionRepointer(kanbanSessionRepointer{svc: repointer})
	services.SetMaintenanceOptions(m.shared.sessionMaintenance.maintenanceOptions())
	// 自动收尾默认开；零值 Service 仍是关闭，只有装配处按配置打开。
	services.Kanban.SetAutoFinishEnabled(m.shared.worktree.autoFinishEnabled())
	// 外部通道（飞书）是进程级一份；本账户的看板把卡片交给它，账户身份由适配器固定。
	services.Feishu = m.shared.feishu
	if notifier := feishuCardNotifierFor(m.shared, userID); notifier != nil {
		services.Kanban.SetCardNotifier(notifier)
	}
	// 工作流库属共享控制面数据（主节点一份），每账户的 Kanban 实例共用同一份；
	// 不接的话 /api/workflows 一律 503，迁移入口也就无从谈起。
	services.Kanban.Workflows = m.shared.workflows
	// worker 的数据面工作区：本地草稿 + 只读镜像。controller/edge 不写它们；
	// 版本解析按 control → mirror、草稿引用按 local 的顺序回退。
	services.Kanban.LocalWorkflows = m.shared.localWorkflows
	services.Kanban.MirrorWorkflows = m.shared.mirrorWorkflows
	// 按需拉取主控目录（仅 worker 装配）；nil 时解析 miss 不发网络请求。
	services.Kanban.WorkflowRemote = m.shared.workflowRemote
	// worker 的发布/删除必须走 relay 到主控；nil 时 handler 明确失败，
	// 绝不回退到直接写本机控制面副本。
	services.WorkflowRelay = m.shared.workflowRelay
	services.Scheduled.SetWorkflowRunner(services)
	// 对话式活动流事件走本账户的 WS hub（Task 7）：hub 每账户独立，跨账户不能泄漏。
	services.Kanban.SetActivityBroadcaster(api.NewTaskActivityBroadcaster(services))
	// 任务消息（message_queue 真值）的入队/取消事件同样走本账户 hub。
	services.Kanban.SetTaskMessageBroadcaster(api.NewTaskMessageBroadcaster(services))
	services.Kanban.SetRunner(services)
	// Workflow Agent 节点走独立端口（D2/D5），不得经 legacy StageRun 双写。
	services.Kanban.SetWorkflowNodeRunner(services)
	services.Kanban.SetWorkflowCommentSender(services)
	// 所有账户共用同一把物理工作树 writer gate（D15）；每账户一把等于没锁。
	services.Kanban.SetWriterGate(m.shared.writerGate)
	services.Kanban.SetParallelMainTree(m.shared.parallelMainTreeEnabled())
	services.Kanban.SetParallelBranches(m.shared.parallelBranchesEnabled())
	if limit, ok := m.shared.parallelBranchLimitValue(); ok {
		services.Kanban.SetParallelBranchLimit(limit)
	}
	services.Kanban.SetRouterConfig(m.shared.routerConfig)
	// 自动选择 workflow 用与 Router 同一套 agent/model；model 由 config 指定
	// （生产用 ok 这类便宜模型）。未配置 agent 时返回 nil，保持旧回退。
	services.Kanban.SetWorkflowLLM(api.NewWorkflowLLMClient(services, m.shared.routerConfig.Agent, m.shared.routerConfig.Model))
	// 执行节点只写自然语言；结果转换（outcome/summary）由 Router 模型完成。
	services.SetWorkflowOutputLLM(api.NewWorkflowLLMClient(services, m.shared.routerConfig.Agent, m.shared.routerConfig.Model))
	// 结算结果压缩（task #87）：同一套便宜 agent/model，把节点原文压成一段短总结。
	// 未配置 agent 时 NewWorkflowLLMClient 返回 nil，压缩器缺席 → 保持原文。
	services.Kanban.SetSummaryCompressor(api.NewWorkflowSummaryCompressor(services, m.shared.routerConfig.Agent, m.shared.routerConfig.Model))
	// Router 的 agent 适配器就是本账户的 AppContext（跑隐藏 TypeRouter 会话）。
	services.Kanban.SetRouterAgent(services)
	if seam := workspaceBuildTestSeam; seam.routerAgent != nil || seam.readGrant != nil {
		if seam.routerAgent != nil {
			services.Kanban.SetRouterAgent(seam.routerAgent(services))
		}
		if seam.readGrant != nil {
			services.Kanban.SetProjectDialogReadGrant(seam.readGrant(services))
		}
	}
	// 生产接线：没有显式测试授权覆盖且存在控制端项目存储时，按当前项目归属/
	// 有效委托动态解析只读授权；缺少可信来源时来源自身拒绝，不自动授予。
	projects, owners := m.shared.projectMap, m.shared.projectOwnerIndex
	// Profiles have distinct registries and session stores. The same root ID can
	// refer to unrelated directories, so scope Router bindings the same way.
	if !primary && projects != nil && owners != nil {
		dir := filepath.Join(configDir, "project-router")
		projects, err = controlsync.NewProjectMapAt(dir)
		if err != nil {
			return nil, err
		}
		owners, err = controlsync.NewProjectOwnerIndexAt(dir)
		if err != nil {
			return nil, err
		}
	}
	if projects != nil && owners != nil {
		services.ChatProjects = projects
		services.Kanban.SetProjectOwnerIndexPort(&api.ProjectOwnerIndexAdapter{
			Map: projects, Index: owners,
		})
	}
	if (m.shared.projectMap != nil || m.shared.projectOwnerIndex != nil) &&
		workspaceBuildTestSeam.readGrant == nil {
		src := newProjectDialogReadGrantSource(m, services.Kanban).(*projectDialogReadGrantSource)
		src.accountID, src.projects, src.owners = userID, projects, owners
		// Workspace identity is needed before the optional approval channel is attached.
		services.Kanban.SetApprovalUserProvider(services.RuntimeUserID)
		services.Kanban.SetProjectDialogReadGrantSource(src)
		if projects != nil && owners != nil {
			services.ProjectPilotControl = m.pilotControl(services, src)
			services.Kanban.ProjectTaskIntake = services.ProjectPilotControl.DialogTaskIntake(services)
			services.Kanban.ProjectReviewAllowed = services.ProjectReviewerAvailable
		}
	}
	services.Kanban.SetRouterBroadcaster(api.NewTaskRouterDecisionBroadcaster(services))
	services.WireFinishTeardown(services.Kanban)
	services.WireSessionRunningProbe(services.Kanban)
	// 人工「终止」要真的打断主会话里正在跑的回合；没有这个端口就只能结算回复行，
	// 会话那边的工具调用会继续跑到下一轮才停。
	services.Kanban.SetSessionTurnCanceller(services.CancelTaskSessionTurn)
	services.Kanban.SetNodeQuestionDeliverer(services)
	services.WireFoldUsageReader(services.Kanban)
	// Router 读节点会话转录（router_read_node_session）：只读本任务会话的文本块。
	services.WireRouterTranscriptReader(services.Kanban)
	// 看板任务归档的会话级联只打标记、不删后代（#86，用户裁定 A）。
	services.Kanban.SetSessionArchiver(api.NewTaskSessionArchiver(services))
	for _, root := range services.ListRoots() {
		services.Kanban.SetWorkflowNodeCancellerForRoot(root.ID, workflowNodeCanceller{rootID: root.ID, svc: services})
		// 取消只打断回合、不收进程；这条端口负责把节点专开的会话关掉（agent 池随之
		// 杀整棵进程树）。缺了它，被取消的节点 CLI 会一直挂着，下一轮再拉新 attempt。
		services.Kanban.SetWorkflowNodeTerminatorForRoot(root.ID, workflowNodeTerminator{rootID: root.ID, svc: services})
		// WP-03 启动恢复：必须在 KickPending（异步起 RunTask）之前同步执行，
		// 否则 pending 的 ContinueRequest 会被执行体先消费掉。探针按 root 传入（每个 root
		// 有自己的 session manager）；不可确定时 RecoverOnStartup 标 unknown 并把任务置
		// waiting_user，随后 KickPending 会跳过它 —— 不自动重发。
		probe := services.SessionStateProbeForRoot(root.ID)
		if plan, err := services.Kanban.RecoverOnStartupForRoot(m.ctx, root.ID, probe); err != nil {
			// DB 坏/ctx 取消不阻塞启动：request 行仍在，下次启动再恢复。
			log.Printf("[kanban/recover] root=%s recover error=%v", root.ID, err)
		} else if plan.NeedsUser {
			log.Printf("[kanban/recover] root=%s needs-user unknown=%v", root.ID, plan.UnknownTaskIDs)
		}
		// 对账后主动恢复两个执行模式的持久留言，不等下一条消息触发懒加载。
		if mode := services.Kanban.RouterConfig().ModeForRoot(root.ID); mode == kanban.RouterModeRoute || mode == kanban.RouterModeCoordinate {
			services.Kanban.RouterServiceForRoot(root.ID)
		}
	}
	// 会话水位兜底（批次 4）：工具调用间隙没有帧，30s 节流不会触发，定时补写库内副本。
	services.Kanban.StartTurnWatermarkFlusher(m.ctx)
	// OOB 会话回合的重启恢复（C2）：超过 30 分钟的标记每分钟扫一次，不再依赖
	// 「回合结束」回调活到重启之后。
	services.Kanban.StartOutOfBandRecovery(m.ctx)
	// 完成复核的运行期看门狗：复核 goroutine 异常退出后，界面不能永远停在
	// 「正在独立复核」等下一次进程重启。
	services.Kanban.StartCompletionVerifierWatchdog(m.ctx)
	// 卡死会话巡检与死 PID 锁清理是数据面能力，逐节点本地执行；主账户负责锁，
	// 避免多账户重复扫同一份 ~/.claude/sessions。
	startSessionMaintenanceSweeper(m.ctx, &usecase.Service{Registry: services}, func() []string {
		roots := services.ListRoots()
		ids := make([]string, 0, len(roots))
		for _, root := range roots {
			ids = append(ids, root.ID)
		}
		return ids
	}, m.shared.worktree, m.shared.sessionMaintenance, primary)
	// 一次性 dispatch 会话是隐藏控制面，按 job TTL 回收，与 job 生命周期同窗。
	startDispatchSessionSweeper(m.ctx, services)
	githubImportSvc, err := githubimport.NewService(services)
	if err != nil {
		return nil, err
	}
	services.GitHub = githubImportSvc

	// 节点级运行时上下文在 build 时落到账户的 AppContext：usecase 的临建
	// Service 都靠它拿到 node/session 身份与 agent pool 的托管 env。
	_, nodeName := m.NodeIdentity()
	m.applyRuntimeContext(services, userID, nodeName, m.localLoopbackBase())
	// 只恢复已授权的权威项目主上下文；没有有效授权或 Router 未启用时不启动消费者。
	services.Kanban.StartProjectDialogSupervisor(m.ctx)
	services.StartTaskWakes(m.ctx)

	log.Printf("[workspace] 已就绪 user=%s primary=%v projects=%s meta=%s",
		userID, primary, filepath.Dir(registryPath), metaRoot)
	return services, nil
}

// 每个账户独立建看板，撤权始终走实际承载会话的执行池，包括后来加入的项目。
func newWorkspaceKanban(services *api.AppContext) *kanban.Service {
	svc := kanban.NewService(services)
	if pool := services.GetAgentPool(); pool != nil {
		svc.WorkerRevoker = pool
	}
	return svc
}
