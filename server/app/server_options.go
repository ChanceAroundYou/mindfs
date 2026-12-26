package app

import (
	"mindfs/server/internal/agent/fold"
	"time"

	"mindfs/internal/profile"
)

// RelayOptions 是拨出中继隧道的独立配置：worker 不需要控制面同步库也能拨。
// 与 ControlSyncOptions 刻意分开，避免给 worker 顺带装配控制面。
type RelayOptions struct {
	Enabled      bool
	PrimaryURL   string
	Token        string
	InstanceID   string
	Name         string
	CAFile       string
	Role         string
	IdleChannels int
	MaxChannels  int
}

// DispatchRemoteOptions configures cross-node dispatch (design scheme C).
type DispatchRemoteOptions struct {
	// Enabled exposes the target-side execution endpoint. Default false.
	Enabled bool
	// NodeTokenFile is the shared node link token file. Empty means the target
	// accepts only direct loopback callers and the origin sends no token.
	NodeTokenFile string
}

type StartOptions struct {
	SessionLinks []SessionLink
	Version      string
	Args         []string
	// Profile 是本次启动解析出的身份。StateDir/TokenDir 为空时由 Start 回落到
	// configDir；本地管理面与 control_sync.db 使用 StateDir，配置里的提示词/固定项
	// 仍留在 configDir。
	Profile profile.Selection
	// OnReady 在 net.Listen 成功后调用一次（此时才说明启动成功）。cli 用它标记
	// profile last_good；失败路径不会调用。
	OnReady         func()
	AgentConfigPath string
	// AgentConfigSyncEnabled 控制共享配置（~/.agents）的后台双向同步。
	// nil = 保持旧行为（启用）；显式 false 时只关闭同步，不影响配置读取与备份。
	AgentConfigSyncEnabled *bool
	WebPushEnabled         bool
	// WebPushRelayURL 非空时，本节点把通知交给控制节点代发（worker 用）。
	// 控制节点自己不配置：它就是中继的接收方。
	WebPushRelayURL string
	NotifyScript    string
	UseTLS          bool
	CertFile        string
	KeyFile         string
	// Role 决定这台机器提不提供控制面与前端。空 = control（改造前的行为）。
	//
	// 用 string 而不是 nodeinfo.Role：真正的入口 cli/cmd 在根 module，
	// import 不到 server/internal/nodeinfo（Go internal 规则），
	// 而它是唯一需要设置这个字段的地方。值在使用点统一 Normalize。
	Role string
	// NodeID/NodeName 是本机身份。NodeID 参与前端 scope 键与本地持久化，
	// 主控缺省 home，边缘取 control_sync.instance_id。空值由缺省补齐。
	NodeID   string
	NodeName string
	// Feishu 是外部通道（飞书）的本机配置。Enabled=false（缺省）时通道不创建。
	Feishu FeishuOptions
	// 根级飞书中继配置：FeishuRelayURL 是 worker 把卡片/回答交给控制节点的地址，
	// FeishuNodeID 是本节点在飞书项目目录里的名字。两者只走 config.json。
	FeishuRelayURL string
	FeishuNodeID   string
	// Task Router 是节点本地配置；cli/cmd 不能 import server/internal/kanban，
	// 所以入口只传字符串/时长，在 Start 里归一化成 kanban.RouterConfig。
	RouterMode          string
	RouterAgent         string
	RouterModel         string
	RouterEffort        string
	RouterTurnTimeout   time.Duration
	RouterIdleClose     time.Duration
	TaskRouterSelection RouterSelection
	RouterLiveTuning    func() (RouterTuning, bool)
	RouterRoots         map[string]string
	// RouterSupervision* 是主动监管的开关与预算（config.json 的 router.supervision）。
	// 空模式 = off；预算 <=0 由 kanban 归一化成默认值。
	RouterSupervisionMode              string
	RouterSupervisionMaxRetriesPerNode int
	RouterSupervisionMaxActionsPerRun  int
	RouterSupervisionMaxActionsPerHour int
	RouterSupervisionQuotaHoldSeconds  int
	// TaskAgent / TaskModel 是新任务派发的默认 Agent 与模型（节点本地
	// config.json 的 task 段）。空值 = 内建 claude + haiku，见
	// taskConfigFromOptions。
	TaskAgent string
	TaskModel string
	// WorkflowParallelMainTree 控制没有独立 worktree 的任务是否共用主树并行写。
	// 入口 flag 默认 true；config.json 的 workflow.parallel_main_tree 可关闭。
	WorkflowParallelMainTree bool
	// WorkflowParallelBranches 控制同一轮 Run 内只读 Agent 分支是否并发执行。
	// 入口 flag 与 workflow.parallel_branches 均默认开启。
	WorkflowParallelBranches bool
	// WorkflowParallelBranchLimit 是只读分支并发开启时一批最多推进的节点数。
	// 入口 flag 默认 4；0 表示不额外限流（整个就绪前沿同批并发）。
	WorkflowParallelBranchLimit int
	// LiveCompact 是节点本地的上下文活压缩配置。空值 = off。
	// 入口传字符串/整数，app 再转成 proxy.LiveCompactConfig，原因同 Router。
	LiveCompactMode             string
	LiveCompactKeepRounds       int
	LiveCompactKeepTailTokens   int
	LiveCompactMinBlockTokens   int
	LiveCompactMinBodyBytes     int
	LiveCompactMaxDriftMessages int
	// Rail gate and fold budget (design §12.7). Zero values mean the proxy
	// defaults; a negative LiveCompactRailTokens disables the gate.
	LiveCompactRailTokens       int
	LiveCompactMinFoldBytes     int
	LiveCompactMaxFoldBytes     int
	LiveCompactLargeBlockTokens int
	// LiveCompactDisableFile 是急停文件；空值 = <config-dir>/context/DISABLED。
	LiveCompactDisableFile string
	// LiveCompactArchiveDir 是折叠存档根；空值 = <config-dir>/context。
	LiveCompactArchiveDir string
	// LiveCompactPrefixGuard 是 preserved-thinking 前缀闸门；nil = 开。
	LiveCompactPrefixGuard        *bool
	LiveCompactPrefixUnsafeModels []string
	// LiveCompactColdFold 是冷缓存择时折叠；nil = 开。
	LiveCompactColdFold         *bool
	LiveCompactColdRailTokens   int
	LiveCompactCacheTTLSeconds  int
	LiveCompactNetSavingsTokens int
	LiveCompactBatchInterval    int
	LiveCompactWindowTokens     int
	// LiveCompactFirstForward 是首次精简开关；nil = 开。阈值 0 = 默认。
	LiveCompactFirstForward           *bool
	LiveCompactFirstForwardMinBytes   int
	LiveCompactFirstForwardMinSavings int
	// LiveCompactHarnesses 按 harness 覆盖上面的策略（`live_compact.harness.*`）。
	// nil = 所有 harness 都用节点配置。
	LiveCompactHarnesses map[string]LiveCompactHarnessOverride
	// ControlSync 是控制面同步（离线优先本地控制面）。nil / Enabled=false 时
	// 一切保持改造前的行为：不建库、不采集、不转发、端点 404。
	ControlSync *ControlSyncOptions
	// Relay 是独立的中继拨出配置（worker/edge）；与 ControlSync 解耦，
	// 两者都为 nil 时机器保持改造前行为。
	Relay *RelayOptions
	// DispatchRemote 是跨节点派发的本节点配置。nil / Enabled=false 时目标端执行
	// 端点按 404 处理，行为与旧二进制一致。
	DispatchRemote *DispatchRemoteOptions
	// SessionHygiene 是会话卫生策略（config.json 的 session_hygiene）。零值 =
	// 默认策略（开启），见 sessionHygieneConfigFromOptions。
	SessionHygiene SessionHygieneOptions
	// Worktree 是任务 worktree 的自动收尾与巡检策略（config.json 的 worktree）。
	// 零值 = 自动收尾开启、巡检间隔 10 分钟。
	Worktree WorktreeOptions
	// SessionMaintenance 是无损会话维护策略（config.json 的 session_maintenance）。
	// 零值 = 开启、巡检间隔 10 分钟、改写真转录前保留 .bak。
	SessionMaintenance SessionMaintenanceOptions
	// UpdateAutoInstall 打开静默自动更新（config.json 的 update.auto_install）。
	// 默认 false，且只该由 Windows 独立安装包打开：装完会重启进程，而 Unix 的
	// systemd 单元是 Restart=on-failure + 替换进程 setsid 脱离 cgroup ——
	// 静默重启等于让服务从 systemd 眼里消失，还会腰斩正在跑的 agent 回合。
	UpdateAutoInstall bool
	// UpdateReleaseBase / UpdateRawBase 是可插拔的更新源基址（config.json 的
	// update.release_base / update.raw_base）。零值 = GitHub（发布默认）。
	// 指向内网镜像时产物与同一份签名 manifest 从镜像取，校验照旧。
	UpdateReleaseBase string
	UpdateRawBase     string
}

// SessionHygieneOptions 是节点本地的超长会话提示策略。它只影响本机，不走控制面。
//
// 零值不是「关闭」而是「默认值」：这个特性按用户裁定默认开启，要关必须显式写
// enabled=false。时长上限等以秒为单位，0 = 用默认值。
type SessionHygieneOptions struct {
	Enabled        *bool
	ActiveSeconds  int
	ContextPercent int
	IdleGapSeconds int
	Harnesses      map[string]SessionHygieneHarnessOverride
}

// WorktreeOptions 只走节点本地 config.json。指针区分「没写」与显式关闭。
type WorktreeOptions struct {
	AutoFinish           *bool
	SweepIntervalMinutes int
}

// SessionMaintenanceOptions 只做无损维护的开关；enabled 控制自动巡检，
// 手动入口（HTTP / Router）不因它关闭而消失。
type SessionMaintenanceOptions struct {
	Enabled              *bool
	SweepIntervalMinutes int
	KeepBackups          *bool
}

// SessionHygieneHarnessOverride 按 harness 覆盖全局阈值；0 = 沿用全局值。
type SessionHygieneHarnessOverride struct {
	ActiveSeconds  int
	ContextPercent int
	IdleGapSeconds int
}

// LiveCompactHarnessOverride 是 fold.HarnessOverride 的可导入别名。
// `cli/cmd` 不在 server/ 下，不能直接引用 internal 包，但它正是 `make build`
// 安装的那个命令，所以这条配置只能经由本别名交到它手里。
type LiveCompactHarnessOverride = fold.HarnessOverride

// taskConfig 是新任务派发的默认 Agent/模型。它是节点本地配置，不进控制面：
// 每台机器装了什么 Agent 各不相同。
type taskConfig struct {
	Agent string
	Model string
}
