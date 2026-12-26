package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/app"
)

type startupConfig struct {
	ProjectSessionLinks []app.SessionLink `json:"project_session_links"`
	RemoteSessionLinks  []app.SessionLink `json:"remote_session_links"`
	SessionLinks        []app.SessionLink `json:"session_links"`
	Addr                *string           `json:"addr"`
	WebPush             *bool             `json:"webPush"`
	WebPushFlag         *bool             `json:"web-push"`
	// WebPushRelayURL 是「把本节点通知交给控制节点代发」的地址，只有 worker 需要。
	// 只在 config.json 里配：它是每台机器的部署事实，不适合跟着命令行到处走。
	WebPushRelayURL *string `json:"web_push_relay_url"`
	Foreground      *bool   `json:"foreground"`
	TLS             *bool   `json:"tls"`
	Cert            *string `json:"cert"`
	Key             *string `json:"key"`
	AgentConfig     *string `json:"agent-config"`
	NotifyScript    *string `json:"notify-script"`
	// AgentConfigSync 控制共享配置（~/.agents）的后台双向同步。
	// 不配置 = 启用（改造前的行为）；显式 enabled=false 时只停同步。
	AgentConfigSync *startupAgentConfigSync `json:"agent_config_sync"`
	// Role 决定这台机器提不提供控制面与前端；worker 只提供数据面。
	// 不配置 = control = 改造前的行为。
	Role   *string              `json:"role"`
	Router *startupRouterConfig `json:"router"`
	// Task 是新任务派发默认 Agent/模型的节点本地配置。只走 config.json：
	// 它是每台机器的部署事实（装了什么 Agent），不做命令行 flag。
	Task     *startupTaskConfig     `json:"task"`
	Workflow *startupWorkflowConfig `json:"workflow"`
	// LiveCompact 是节点本地的上下文活压缩配置。不配置 = off。
	LiveCompact *startupLiveCompactConfig `json:"live_compact"`
	// SessionHygiene 是超长会话提示的节点本地策略。不配置 = 开启（默认值）。
	SessionHygiene *startupSessionHygieneConfig `json:"session_hygiene"`
	// Worktree 是任务收尾的自动能力，默认开；只走 config.json，不随控制面同步。
	Worktree *startupWorktreeConfig `json:"worktree"`
	// SessionMaintenance 是无损会话维护（巡检、清死 PID 锁、备份策略）。
	SessionMaintenance *startupSessionMaintenanceConfig `json:"session_maintenance"`
	// Channels 是外部通道（飞书等）的本机配置。不配置 = 全关。
	Channels *startupChannelsConfig `json:"channels"`
	// ControlSync 是控制面同步（离线优先本地控制面）。不配置 = 默认启用（只对
	// control 节点成立；worker 整段跳过），见 controlSyncOptions。
	ControlSync *startupControlSyncConfig `json:"control_sync"`
	// Dispatch 是跨节点派发（方案 C）的本机配置。不配置 = 执行端点关闭。
	Dispatch *startupDispatchConfig `json:"dispatch"`
	// Enrollment 是节点向 controller 登记/拨中继的独立配置段。
	// worker 用它拨 relay 而不装配控制面；edge 用它替代从 control_sync 派生。
	Enrollment *startupEnrollmentConfig `json:"enrollment"`
	// Update 是自更新策略。不配置 = 只查不装（默认行为，也是唯一安全的默认值）。
	Update *startupUpdateConfig `json:"update"`
	// Node 是本机身份。不配置 = 主控 home/主控；边缘缺省取 control_sync.instance_id。
	Node *startupNodeConfig `json:"node"`
	// 根级飞书中继配置：只在 config.json，没有对应 flag。
	FeishuRelayURL *string `json:"feishu_relay_url"`
	FeishuNodeID   *string `json:"feishu_node_id"`
}

type startupAgentConfigSync struct {
	Enabled *bool `json:"enabled"`
}

// agentConfigSyncEnabled 把配置折叠成 StartOptions 的三态：
// 未配置 = nil（保持启用），显式配了 = 按值。
func agentConfigSyncEnabled(cfg startupConfig) *bool {
	if cfg.AgentConfigSync == nil {
		return nil
	}
	enabled := true
	if cfg.AgentConfigSync.Enabled != nil {
		enabled = *cfg.AgentConfigSync.Enabled
	}
	return &enabled
}

// startupNodeConfig 是本机在节点表与前端里的身份。
//
// id 参与 scope 键与本地持久化，安装后不应随手改；name 只用于展示，
// 设置页可改，安装向导写入。两者都缺省时交给 app.resolveNodeIdentity 兜底：
// 主控 home/主控，边缘取 control_sync.instance_id。
type startupNodeConfig struct {
	ID   *string `json:"id"`
	Name *string `json:"name"`
}

// nodeIdentity 取出显式配置的身份（可能是空串，由 app 侧补缺省）。
func nodeIdentity(cfg startupConfig) (string, string) {
	if cfg.Node == nil {
		return "", ""
	}
	var id, name string
	if cfg.Node.ID != nil {
		id = strings.TrimSpace(*cfg.Node.ID)
	}
	if cfg.Node.Name != nil {
		name = strings.TrimSpace(*cfg.Node.Name)
	}
	return id, name
}

// startupControlSyncConfig 是 control_sync 段。
//
// 同步通道搬运的整份控制面里有口令 hash，所以 token 只认 token_file：不提供内联
// token 字段，也不做 flag —— 密钥不该出现在 config.json 或进程参数里。
type startupControlSyncConfig struct {
	Enabled    *bool   `json:"enabled"`
	Role       *string `json:"role"` // primary（默认）| edge
	InstanceID *string `json:"instance_id"`
	PrimaryURL *string `json:"primary_url"`
	CAFile     *string `json:"ca_file"`
	TokenFile  *string `json:"token_file"`
	// RelayName 是边缘期望的对外名字（主控 /relay/<name>/）。留空取主机名。
	//
	// 只是候选名：最终值由主控分配并回写，边缘这边改了不会搬走已有的地址。
	RelayName *string `json:"relay_name"`
	// RelayBaseURL 是主控自己的对外基址（https://<域名>[/前缀]）。
	//
	// 主控留空即可 —— 它从边缘拨进来的请求里读出 scheme+Host，比人填一遍更准。
	// 只有反向代理改写了 Host、靠请求推不准时才需要显式写。
	RelayBaseURL *string `json:"relay_base_url"`
}

// startupWorktreeConfig 只影响本机。auto_finish 为 nil 或 true 都开，false 显式关。
type startupWorktreeConfig struct {
	AutoFinish           *bool `json:"auto_finish"`
	SweepIntervalMinutes *int  `json:"sweep_interval_minutes"`
}

// startupSessionMaintenanceConfig 只做无损维护。enabled 管自动巡检；
// keep_backups 为 nil 或 true 都保留 .bak，只有显式 false 才不留。
type startupSessionMaintenanceConfig struct {
	Enabled              *bool `json:"enabled"`
	SweepIntervalMinutes *int  `json:"sweep_interval_minutes"`
	KeepBackups          *bool `json:"keep_backups"`
}

// startupUpdateConfig 是 update 段。
//
// AutoInstall 默认 false，且**只能**由 Windows 独立安装包写 true：装更新会替换二进制并
// 重启进程，Unix 侧 systemd 是 Restart=on-failure（退出码 0 不重拉）而替换进程又 setsid
// 脱离了 cgroup —— 静默重启等于让服务从 systemd 眼里消失；本机与 worker 上还会顺手
// 杀掉正在跑的 claude 子进程。详见 server/internal/update/auto_install.go。
type startupUpdateConfig struct {
	AutoInstall *bool `json:"auto_install"`
	// ReleaseBase / RawBase 是可插拔的更新源基址（见 server/internal/update/source.go）。
	// 不配 = GitHub（发布默认）。配成内网镜像后产物与**同一份签名 manifest**
	// 从镜像取，签名校验照旧——换源不等于降安全性。镜像必须是 HTTP(S)：
	// 更新跑在 S4U 下，UNC 共享通常拿不到网络凭据。
	ReleaseBase *string `json:"release_base"`
	RawBase     *string `json:"raw_base"`
}

// startupDispatchConfig 是跨节点派发（方案 C）的本机配置。不配置 = 关闭：
// 目标端执行端点默认不暴露，行为与旧二进制一致。
type startupDispatchConfig struct {
	Remote *startupDispatchRemoteConfig `json:"remote"`
}

type startupDispatchRemoteConfig struct {
	Enabled       *bool   `json:"enabled"`
	NodeTokenFile *string `json:"node_token_file"`
}

// startupSessionHygieneConfig 只影响本机。它是少数「不配置也生效」的特性：
// 用户裁定默认开、配置可关，所以 Enabled 用指针区分「没写」与「显式关闭」。
type startupSessionHygieneConfig struct {
	Enabled        *bool                                   `json:"enabled"`
	ActiveHours    *float64                                `json:"active_hours"`
	ContextPercent *int                                    `json:"context_percent"`
	OverLineTurns  *int                                    `json:"over_line_turns"`
	IdleGapMinutes *int                                    `json:"idle_gap_minutes"`
	Harness        map[string]startupSessionHygieneHarness `json:"harness"`
	// Deprecated: 阈值改成按上下文窗口的百分比算，绝对 token 数不再有对应语义。
	// 仍然解析它是为了能打一条明确的日志，而不是让旧配置静默换含义。
	ContextTokens *int `json:"context_tokens"`
	// Deprecated: hint_turns 和 over_line_turns 只兼容旧配置，均不再生效。
	HintTurns *int `json:"hint_turns"`
}

// startupSessionHygieneHarness 只写与全局值不同的字段。
type startupSessionHygieneHarness struct {
	ActiveHours    *float64 `json:"active_hours"`
	ContextPercent *int     `json:"context_percent"`
	OverLineTurns  *int     `json:"over_line_turns"`
	IdleGapMinutes *int     `json:"idle_gap_minutes"`
	// Deprecated: see startupSessionHygieneConfig.ContextTokens.
	ContextTokens *int `json:"context_tokens"`
	// Deprecated: see startupSessionHygieneConfig.HintTurns.
	HintTurns *int `json:"hint_turns"`
}

// startupLiveCompactConfig 只影响本机，不走控制面共享。mode 默认 off；
// shadow 只测量不生效，on 在 Phase B1 之后才会改写请求。
type startupLiveCompactConfig struct {
	Mode             *string `json:"mode"`
	KeepRounds       *int    `json:"keep_rounds"`
	KeepTailTokens   *int    `json:"keep_tail_tokens"`
	MinBlockTokens   *int    `json:"min_block_tokens"`
	MinBodyBytes     *int    `json:"min_body_bytes"`
	MaxDriftMessages *int    `json:"max_drift_messages"`
	// Rail gate and fold budget (design §12.6). No CLI flags: these are node
	// tuning knobs, not something to carry on every command line.
	RailTokens *int `json:"rail_tokens"`
	// Deprecated: merged into keep_tail_tokens. Still parsed so an old config
	// keeps meaning what it meant, but only as a fallback when the new key is
	// absent; a deprecation line is logged on every start that uses it.
	TargetTokens     *int `json:"target_tokens"`
	MinFoldBytes     *int `json:"min_fold_bytes"`
	MaxFoldBytes     *int `json:"max_fold_bytes"`
	LargeBlockTokens *int `json:"large_block_tokens"`
	// Prefix guard and cold-cache timing (design 2026-11-20 §4/§5). Pointers so
	// "absent" keeps the default (both on) instead of reading as false.
	PrefixGuard        *bool    `json:"prefix_guard"`
	PrefixUnsafeModels []string `json:"prefix_unsafe_models"`
	ColdFold           *bool    `json:"cold_fold"`
	ColdRailTokens     *int     `json:"cold_rail_tokens"`
	CacheTTLSeconds    *int     `json:"cache_ttl_seconds"`
	NetSavingsTokens   *int     `json:"net_savings_tokens"`
	BatchInterval      *int     `json:"batch_interval"`
	// WindowTokens is an explicit request window override for policy and
	// rebuilding estimates; absent lets the adapter/model table decide.
	WindowTokens *int `json:"window_tokens"`
	// FirstForward is tri-state: absent (nil) keeps the default on; false
	// disables the first-forward pass without turning off phase-2 folding.
	FirstForward           *bool `json:"first_forward"`
	FirstForwardMinBytes   *int  `json:"first_forward_min_bytes"`
	FirstForwardMinSavings *int  `json:"first_forward_min_savings"`
	// Harness 按 harness 覆盖上面的策略（`live_compact.harness.codex.*`）。
	Harness map[string]startupLiveCompactHarnessConfig `json:"harness"`
}

// startupLiveCompactHarnessConfig 只写与节点值不同的字段；缺省字段沿用全局值。
type startupLiveCompactHarnessConfig struct {
	Enabled        *bool `json:"enabled"`
	KeepRounds     *int  `json:"keep_rounds"`
	KeepTailTokens *int  `json:"keep_tail_tokens"`
	MinBlockTokens *int  `json:"min_block_tokens"`
	MinBodyBytes   *int  `json:"min_body_bytes"`
	RailTokens     *int  `json:"rail_tokens"`
	// Deprecated: see startupLiveCompactConfig.TargetTokens.
	TargetTokens           *int  `json:"target_tokens"`
	MinFoldBytes           *int  `json:"min_fold_bytes"`
	MaxFoldBytes           *int  `json:"max_fold_bytes"`
	LargeBlockTokens       *int  `json:"large_block_tokens"`
	ColdFold               *bool `json:"cold_fold"`
	ColdRailTokens         *int  `json:"cold_rail_tokens"`
	CacheTTLSeconds        *int  `json:"cache_ttl_seconds"`
	NetSavingsTokens       *int  `json:"net_savings_tokens"`
	BatchInterval          *int  `json:"batch_interval"`
	WindowTokens           *int  `json:"window_tokens"`
	FirstForward           *bool `json:"first_forward"`
	FirstForwardMinBytes   *int  `json:"first_forward_min_bytes"`
	FirstForwardMinSavings *int  `json:"first_forward_min_savings"`
}

// startupWorkflowConfig 是工作流执行的节点本地开关。不配置 = 默认值（并行开启）。
type startupWorkflowConfig struct {
	// ParallelMainTree 控制没有独立 worktree 的任务是否共用主树并行写。
	ParallelMainTree *bool `json:"parallel_main_tree"`
	// ParallelBranches 控制同一轮 Run 内只读 Agent 分支是否并发执行。默认开启。
	ParallelBranches *bool `json:"parallel_branches"`
	// ParallelBranchLimit 是只读分支并发开启时一批最多推进的节点数。默认 4；
	// 0 表示不额外限流。
	ParallelBranchLimit *int `json:"parallel_branch_limit"`
}

// startupTaskConfig 是新任务派发的默认 Agent/模型。不配置时由 app 归一化为
// claude + haiku。
type startupTaskConfig struct {
	Agent *string `json:"agent"`
	Model *string `json:"model"`
}

// startupRouterConfig 是 Task Router 的节点本地配置。它与 agent-config 同类：
// 只影响本机，不走控制面共享。生产不配置 = mode off。
type startupRouterConfig struct {
	Task        *app.RouterSelection `json:"task,omitempty"`
	Mode        *string              `json:"mode"`
	Agent       *string              `json:"agent"`
	Model       *string              `json:"model"`
	Effort      *string              `json:"effort"`
	TurnTimeout *string              `json:"turn_timeout"`
	IdleClose   *string              `json:"idle_close"`
	Roots       map[string]string    `json:"roots"`
	// Supervision 是主动监管（S0 观测 / S1 影子 / S2 有限执行）。只走 config.json：
	// 预算是节点本地的部署事实，不做命令行 flag。
	Supervision *startupRouterSupervisionConfig `json:"supervision"`
}

// startupRouterSupervisionConfig 的零值 = off + 默认预算（由 kanban 归一化兜底）。
type startupRouterSupervisionConfig struct {
	Mode              *string `json:"mode"`
	MaxRetriesPerNode *int    `json:"max_retries_per_node"`
	MaxActionsPerRun  *int    `json:"max_actions_per_run"`
	MaxActionsPerHour *int    `json:"max_actions_per_hour"`
	QuotaHoldSeconds  *int    `json:"quota_hold_seconds"`
}

// startupFlags 收拢 applyStartupConfig 的操作对象。之前是 11 个位置参数，
// 每加一个配置就要改签名和所有调用点；结构体只增字段，调用点不动。
type startupFlags struct {
	Addr         *string
	WebPush      *bool
	Foreground   *bool
	TLS          *bool
	Cert         *string
	Key          *string
	AgentConfig  *string
	NotifyScript *string
	// WebPushRelayURL 没有对应 flag：只在 config.json 里配（见 startupConfig）。
	WebPushRelayURL *string
	Role            *string

	RouterMode          *string
	TaskRouterSelection *app.RouterSelection
	RouterAgent         *string
	RouterModel         *string
	RouterEffort        *string
	RouterTurnTimeout   *time.Duration
	RouterIdleClose     *time.Duration

	// 任务派发默认值没有 CLI flag：只由 config.json 的 task 段填充。
	TaskAgent *string
	TaskModel *string

	WorkflowParallelMainTree    *bool
	WorkflowParallelBranches    *bool
	WorkflowParallelBranchLimit *int

	LiveCompactMode                   *string
	LiveCompactKeepRounds             *int
	LiveCompactKeepTailTokens         *int
	LiveCompactMinBlockTokens         *int
	LiveCompactMinBodyBytes           *int
	LiveCompactMaxDriftMessages       *int
	LiveCompactRailTokens             *int
	LiveCompactMinFoldBytes           *int
	LiveCompactMaxFoldBytes           *int
	LiveCompactLargeBlockTokens       *int
	LiveCompactPrefixGuard            *bool
	LiveCompactPrefixUnsafeModels     *[]string
	LiveCompactColdFold               *bool
	LiveCompactColdRailTokens         *int
	LiveCompactCacheTTLSeconds        *int
	LiveCompactNetSavingsTokens       *int
	LiveCompactBatchInterval          *int
	LiveCompactWindowTokens           *int
	LiveCompactFirstForward           *bool
	LiveCompactFirstForwardMinBytes   *int
	LiveCompactFirstForwardMinSavings *int

	// 飞书通道没有 CLI flag：只由 config.json 的 channels.feishu 段填充。
	FeishuEnabled          *bool
	FeishuOwnerOpenID      *string
	FeishuLarkCLI          *string
	FeishuCardTTLHours     *int
	FeishuBindings         *[]app.FeishuBinding
	FeishuDefaultRootID    *string
	FeishuPickerTTLHours   *int
	FeishuPickerMax        *int
	FeishuInboundPerMinute *int
	FeishuInboundBurst     *int
	FeishuRelayToken       *string
	FeishuRelayURL         *string
	FeishuNodeID           *string
}

// startupProfile 把「启动时解析一次」的 store 与 selection 一起交给调用方：
// store 用于 MarkBootAttempt / MarkGood / 回滚，selection 用于读配置、写配置与 token 路径。
type startupProfile struct {
	Store     *profile.Store
	Selection profile.Selection
}

// serviceBootOptions 是 app.Start 之前的解析结果：control_sync / relay / 证书 /
// 本机身份。解析失败必须走 boot 失败链路（MarkFailure → Rollback），否则会留下
// 一个永远不会 ready 的 pending 指针。
type serviceBootOptions struct {
	ControlSync       *app.ControlSyncOptions
	Relay             *app.RelayOptions
	NodeID, NodeName  string
	CertFile, KeyFile string
}

// resolveServiceBootOptions 是真实实现；测试替换它以注入 app.Start 之前的失败，
// 不需要真的起服务或生成证书。
var resolveServiceBootOptions = func(cfg startupConfig, nodeRole string, sel profile.Selection, certFlag, keyFlag string, useTLS bool) (serviceBootOptions, error) {
	var opts serviceBootOptions
	cs, err := controlSyncOptions(effectiveStartupConfig(cfg), nodeRole, sel)
	if err != nil {
		return opts, fmt.Errorf("control_sync: %w", err)
	}
	opts.ControlSync = cs
	relay, err := relayOptions(cfg, nodeRole, cs)
	if err != nil {
		return opts, fmt.Errorf("relay: %w", err)
	}
	opts.Relay = relay
	opts.NodeID, opts.NodeName = nodeIdentity(cfg)
	opts.CertFile, opts.KeyFile = certFlag, keyFlag
	if useTLS && (opts.CertFile == "" || opts.KeyFile == "") {
		opts.CertFile, opts.KeyFile, err = app.EnsureTLSCert(opts.CertFile, opts.KeyFile)
		if err != nil {
			return opts, fmt.Errorf("tls cert: %w", err)
		}
	}
	return opts, nil
}

// prepareServiceBoot 包住所有 app.Start 之前的解析；失败统一回滚并把目标写进错误。
func prepareServiceBoot(boot startupProfile, cfg startupConfig, nodeRole, certFlag, keyFlag string, useTLS bool) (serviceBootOptions, error) {
	opts, err := resolveServiceBootOptions(cfg, nodeRole, boot.Selection, certFlag, keyFlag, useTLS)
	if err != nil {
		return opts, failProfileBoot(boot, fmt.Errorf("app.Start 之前的启动准备失败: %w", err))
	}
	return opts, nil
}

// startupReadyTimeout 是等 app.Start 回调 OnReady 的预算。foreground（systemd
// 服务）在 net.Listen 之前要同步跑看板启动恢复：Router Tool/File Step 回放会
// 随历史数据增长，8s 会被击穿并让进程在恢复完成前退出，形成重启死循环。
// 服务给足时间；交互式启动仍用短超时快速报错。
func startupReadyTimeout(foreground bool) time.Duration {
	if foreground {
		return 120 * time.Second
	}
	return 8 * time.Second
}

// waitForStartup 等 app.Start 在 net.Listen 成功后回调 OnReady，或等它先返回错误。
// 不能用「轮询 HTTP 直到成功」代替：监听失败时那只会空等到超时，错过回滚时机。
func waitForStartup(addr string, ready <-chan struct{}, startErr <-chan error, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case <-ready:
			return nil
		case err := <-startErr:
			if err == nil {
				return errors.New("server exited before becoming ready")
			}
			return err
		case <-deadline.C:
			return fmt.Errorf("mindfs did not become ready at %s within %s", addr, timeout)
		}
	}
}

// rollbackStartupFailure 只在「还没 ready」时回滚；ready 之后进程退出属于运行期
// 故障，不应把已成功启动过的 profile 标成失败。
func rollbackStartupFailure(boot startupProfile, ready <-chan struct{}, cause error) error {
	select {
	case <-ready:
		return cause
	default:
		return failProfileBoot(boot, cause)
	}
}

func visitedFlags(flags *flag.FlagSet) map[string]bool {
	visited := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})
	return visited
}
