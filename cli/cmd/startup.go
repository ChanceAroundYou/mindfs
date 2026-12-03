package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/app"
)

type startupConfig struct {
	Addr        *string `json:"addr"`
	WebPush     *bool   `json:"webPush"`
	WebPushFlag *bool   `json:"web-push"`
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
	// SessionHygiene 是超长会话提示与自动压缩的节点本地策略。不配置 = 开启（默认值）。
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

// startupNodeConfig 是本机在节点表与前端里的身份。
//
// id 参与 scope 键与本地持久化，安装后不应随手改；name 只用于展示，
// 设置页可改，安装向导写入。两者都缺省时交给 app.resolveNodeIdentity 兜底：
// 主控 home/主控，边缘取 control_sync.instance_id。
type startupNodeConfig struct {
	ID   *string `json:"id"`
	Name *string `json:"name"`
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
	// Deprecated: renamed to over_line_turns. 语义也变了：旧键数的是「提示出现之后
	// 的第 N 轮」，新键数的是「连续过线的第 N 轮」（含刚过线的那一轮）。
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
	TargetTokens     *int  `json:"target_tokens"`
	MinFoldBytes     *int  `json:"min_fold_bytes"`
	MaxFoldBytes     *int  `json:"max_fold_bytes"`
	LargeBlockTokens *int  `json:"large_block_tokens"`
	ColdFold         *bool `json:"cold_fold"`
	ColdRailTokens   *int  `json:"cold_rail_tokens"`
	CacheTTLSeconds  *int  `json:"cache_ttl_seconds"`
}

// startupWorkflowConfig 是工作流执行的节点本地开关。不配置 = 默认值（主树并行开启）。
type startupWorkflowConfig struct {
	// ParallelMainTree 控制没有独立 worktree 的任务是否共用主树并行写。
	ParallelMainTree *bool `json:"parallel_main_tree"`
	// ParallelBranches 控制同一轮 Run 内只读 Agent 分支是否并发执行。默认关闭。
	ParallelBranches *bool `json:"parallel_branches"`
}

// startupTaskConfig 是新任务派发的默认 Agent/模型。不配置时由 app 归一化为
// claude + sonnet。
type startupTaskConfig struct {
	Agent *string `json:"agent"`
	Model *string `json:"model"`
}

// startupRouterConfig 是 Task Router 的节点本地配置。它与 agent-config 同类：
// 只影响本机，不走控制面共享。生产不配置 = mode off。
type startupRouterConfig struct {
	Mode        *string           `json:"mode"`
	Agent       *string           `json:"agent"`
	Model       *string           `json:"model"`
	Effort      *string           `json:"effort"`
	TurnTimeout *string           `json:"turn_timeout"`
	IdleClose   *string           `json:"idle_close"`
	Roots       map[string]string `json:"roots"`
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

	RouterMode        *string
	RouterAgent       *string
	RouterModel       *string
	RouterEffort      *string
	RouterTurnTimeout *time.Duration
	RouterIdleClose   *time.Duration

	// 任务派发默认值没有 CLI flag：只由 config.json 的 task 段填充。
	TaskAgent *string
	TaskModel *string

	WorkflowParallelMainTree *bool
	WorkflowParallelBranches *bool

	LiveCompactMode               *string
	LiveCompactKeepRounds         *int
	LiveCompactKeepTailTokens     *int
	LiveCompactMinBlockTokens     *int
	LiveCompactMinBodyBytes       *int
	LiveCompactMaxDriftMessages   *int
	LiveCompactRailTokens         *int
	LiveCompactMinFoldBytes       *int
	LiveCompactMaxFoldBytes       *int
	LiveCompactLargeBlockTokens   *int
	LiveCompactPrefixGuard        *bool
	LiveCompactPrefixUnsafeModels *[]string
	LiveCompactColdFold           *bool
	LiveCompactColdRailTokens     *int
	LiveCompactCacheTTLSeconds    *int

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

func loadStartupConfig(path string) (startupConfig, error) {
	cfg, _, err := loadStartupConfigWithProfile(path)
	return cfg, err
}

// loadStartupConfigWithSelection 只在服务启动时使用：它带 boot 状态写入。
func loadStartupConfigWithSelection(path string) (startupConfig, profile.Selection, error) {
	cfg, boot, err := loadStartupConfigWithProfile(path)
	return cfg, boot.Selection, err
}

// loadStartupConfigReadOnly 给只读/管理命令用：解析配置但绝不 CheckPendingStale、
// 不 Rollback、不 MarkBootAttempt、不 MarkFailure，也不迁移 legacy 配置。
// ResolveForRead 在有旧 <root>/config.json 时直接读它，不写 active-profile。
func loadStartupConfigReadOnly(path string) (startupConfig, startupProfile, error) {
	boot, err := resolveStartupSelection(path, false)
	if err != nil {
		return startupConfig{}, startupProfile{}, err
	}
	sel := boot.Selection
	payload, err := os.ReadFile(sel.ConfigPath)
	if errors.Is(err, os.ErrNotExist) && sel.Source != profile.SourceExplicit {
		// 缺省路径没有配置是常态（大多数机器是单节点）。
		return startupConfig{}, boot, nil
	}
	if err != nil {
		return startupConfig{}, boot, fmt.Errorf("read config %s: %w", sel.ConfigPath, err)
	}
	var cfg startupConfig
	if err := json.Unmarshal(payload, &cfg); err != nil {
		return startupConfig{}, boot, fmt.Errorf("decode config %s: %w", sel.ConfigPath, err)
	}
	return cfg, boot, nil
}

// effectiveListenFlags 用「显式 flag 优先」的规则读出命令路径真正要用的
// addr/tls，不改 flag 变量本身 —— 只读命令不该等到 boot 阶段才拿到配置值。
func effectiveListenFlags(cfg startupConfig, explicit map[string]bool, addr string, tls bool) (string, bool) {
	if cfg.Addr != nil && !explicit["addr"] {
		addr = strings.TrimSpace(*cfg.Addr)
	}
	if cfg.TLS != nil && !explicit["tls"] {
		tls = *cfg.TLS
	}
	return addr, tls
}

// resolveStartupSelection 解析本次进程该读哪份配置。forBoot=false 时没有任何
// 状态写入：显式路径直接用，非显式走 Store.ResolveForRead。
func resolveStartupSelection(path string, forBoot bool) (startupProfile, error) {
	boot := startupProfile{}
	if explicit := strings.TrimSpace(path); explicit != "" {
		boot.Selection = explicitStartupSelection(explicit)
		return boot, nil
	}
	dir, err := autoStartConfigDir()
	if err != nil {
		return boot, fmt.Errorf("resolve config dir: %w", err)
	}
	store := profile.NewStore(dir)
	boot.Store = store
	if !forBoot {
		sel, err := store.ResolveForRead("")
		if err != nil {
			return boot, err
		}
		boot.Selection = sel
		return boot, nil
	}
	// 服务启动契约：上次 pending 超时 → 回退 → ResolveForBoot（可能再次回退）
	// → MarkBootAttempt。之后任何失败都走 failProfileBoot。
	if stale := store.CheckPendingStale(time.Now(), 0); stale != "" {
		if target, rbErr := store.Rollback(); rbErr != nil {
			log.Printf("[profile] pending profile %q stale, rollback failed: %v", stale, rbErr)
		} else if target != "" {
			log.Printf("[profile] pending profile %q timed out; rolled back to %q", stale, target)
		}
	}
	resolved, err := store.ResolveForBoot("")
	if err != nil {
		return boot, err
	}
	if resolved.RolledBackFrom != "" {
		log.Printf("[profile] profile %q invalid; rolled back to %q", resolved.RolledBackFrom, resolved.Name)
	}
	boot.Selection = resolved.Selection
	if err := store.MarkBootAttempt(boot.Selection.Name); err != nil {
		// 状态目录不可写不应阻止单节点启动；只是这次无法自动回滚。
		log.Printf("[profile] mark boot attempt %q: %v", boot.Selection.Name, err)
	}
	return boot, nil
}

func explicitStartupSelection(path string) profile.Selection {
	selected := strings.TrimSpace(path)
	dir := filepath.Dir(selected)
	return profile.Selection{
		ConfigPath: selected,
		Dir:        dir,
		StateDir:   dir,
		TokenDir:   dir,
		Source:     profile.SourceExplicit,
		Explicit:   true,
	}
}

// loadStartupConfigWithProfile 是启动流程的唯一 profile 解析点：
//   - 非显式：先处理上次 pending 超时，再 ResolveForBoot（可能回退），随后
//     MarkBootAttempt；此刻起任何配置/校验失败都会 MarkFailure + 回滚；
//   - 显式 -config：不做任何状态标记与回滚，失败就是失败。
func loadStartupConfigWithProfile(path string) (startupConfig, startupProfile, error) {
	// 交接的本地收尾先于任何 profile 解析：如果上次在 commit 之后、激活之前崩溃，
	// 这里补完导入/激活，下面的 ResolveForBoot 才会看到继任者的 profile。
	if strings.TrimSpace(path) == "" {
		if configDir, err := autoStartConfigDir(); err == nil {
			if changed, err := app.RecoverTransfer(context.Background(), configDir); err != nil {
				log.Printf("[transfer] recovery failed: %v", err)
			} else if changed {
				log.Printf("[transfer] recovered pending handoff from %s", configDir)
			}
		}
	}
	boot, err := resolveStartupSelection(path, true)
	if err != nil {
		return startupConfig{}, boot, err
	}
	sel := boot.Selection
	payload, err := os.ReadFile(sel.ConfigPath)
	if errors.Is(err, os.ErrNotExist) {
		// 显式 -config 指到不存在的文件仍然报错：那是操作失误，值得看见。
		// 缺省路径下的文件不存在是常态（大多数机器是单节点，没有 config.json）。
		if !sel.Explicit {
			return startupConfig{}, boot, nil
		}
		return startupConfig{}, boot, fmt.Errorf("read config %s: %w", sel.ConfigPath, err)
	}
	if err != nil {
		return startupConfig{}, boot, failProfileBoot(boot, fmt.Errorf("read config %s: %w", sel.ConfigPath, err))
	}
	// 显式 -config、迁移来的 legacy/default 与 active profile 走同一套角色矩阵：
	// 非法配置不得静默启动。宽松档允许未配对的 edge。
	if err := profile.ValidateFile(sel.ConfigPath); err != nil {
		return startupConfig{}, boot, failProfileBoot(boot, err)
	}
	var cfg startupConfig
	if err := json.Unmarshal(payload, &cfg); err != nil {
		return startupConfig{}, boot, failProfileBoot(boot, fmt.Errorf("decode config %s: %w", sel.ConfigPath, err))
	}
	if warning := exposedAddrWarning(cfg.Addr); warning != "" {
		log.Print(warning)
	}
	return cfg, boot, nil
}

// exposedAddrWarning 提醒操作员：交接保留源 addr 是有意的，但源若绑全网卡，
// 继任者激活后控制面 UI/API 也会跟着暴露到所有网卡。启动日志必须明说。
func exposedAddrWarning(addr *string) string {
	if addr == nil {
		return ""
	}
	raw := strings.TrimSpace(*addr)
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	if host != "0.0.0.0" && host != "::" && host != "[::]" && !strings.HasPrefix(raw, ":") {
		return ""
	}
	return fmt.Sprintf("[profile] WARNING: config addr %q listens on all interfaces; control-plane UI/API will be network-reachable", raw)
}

// failProfileBoot 记录失败并尝试回滚；返回的错误里带目标 profile，方便用户知道
// 下次重启会落到哪里。显式 -config 与没有 store 的路径原样返回。
func failProfileBoot(boot startupProfile, cause error) error {
	if boot.Store == nil || boot.Selection.Explicit {
		return cause
	}
	target, err := boot.Store.MarkFailureAndRollback(boot.Selection.Name, cause)
	if err != nil {
		log.Printf("[profile] mark failure / rollback: %v", err)
		return fmt.Errorf("%w（回退到 profile %q 失败，请检查状态目录）", cause, target)
	}
	if target == "" {
		return cause
	}
	return fmt.Errorf("%w（已回退到 profile %q，修复后重启）", cause, target)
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

// applyStartupConfig 把文件配置落到 flag 变量上，显式 flag 永远胜出。
// 只有「文件值即将生效但解析不了」才返回错误；被 flag 覆盖的坏值不报错，
// 因为它不会影响运行结果。
func applyStartupConfig(cfg startupConfig, explicit map[string]bool, flags startupFlags) error {
	if flags.Addr != nil && cfg.Addr != nil && !explicit["addr"] {
		*flags.Addr = strings.TrimSpace(*cfg.Addr)
	}
	if flags.WebPush != nil {
		if value := firstBool(cfg.WebPush, cfg.WebPushFlag); value != nil && !explicit["web-push"] {
			*flags.WebPush = *value
		}
	}
	if flags.Foreground != nil && cfg.Foreground != nil && !explicit["foreground"] {
		*flags.Foreground = *cfg.Foreground
	}
	if flags.TLS != nil && cfg.TLS != nil && !explicit["tls"] {
		*flags.TLS = *cfg.TLS
	}
	if flags.Cert != nil && cfg.Cert != nil && !explicit["cert"] {
		*flags.Cert = strings.TrimSpace(*cfg.Cert)
	}
	if flags.Key != nil && cfg.Key != nil && !explicit["key"] {
		*flags.Key = strings.TrimSpace(*cfg.Key)
	}
	if flags.AgentConfig != nil && cfg.AgentConfig != nil && !explicit["agent-config"] {
		*flags.AgentConfig = strings.TrimSpace(*cfg.AgentConfig)
	}
	if flags.NotifyScript != nil && cfg.NotifyScript != nil && !explicit["notify-script"] {
		*flags.NotifyScript = strings.TrimSpace(*cfg.NotifyScript)
	}
	if flags.WebPushRelayURL != nil && cfg.WebPushRelayURL != nil {
		*flags.WebPushRelayURL = strings.TrimSpace(*cfg.WebPushRelayURL)
	}
	if flags.FeishuRelayURL != nil && cfg.FeishuRelayURL != nil {
		*flags.FeishuRelayURL = strings.TrimSpace(*cfg.FeishuRelayURL)
	}
	if flags.FeishuNodeID != nil && cfg.FeishuNodeID != nil {
		*flags.FeishuNodeID = strings.TrimSpace(*cfg.FeishuNodeID)
	}
	if flags.Role != nil && !explicit["role"] {
		if value := strings.TrimSpace(stringValue(cfg.Role)); value != "" {
			*flags.Role = value
		} else if cfg.Enrollment != nil {
			if value := strings.TrimSpace(stringValue(cfg.Enrollment.Role)); value != "" {
				*flags.Role = value
			}
		}
	}
	if flags.WorkflowParallelMainTree != nil && !explicit["workflow-parallel-main-tree"] &&
		cfg.Workflow != nil && cfg.Workflow.ParallelMainTree != nil {
		*flags.WorkflowParallelMainTree = *cfg.Workflow.ParallelMainTree
	}
	if flags.WorkflowParallelBranches != nil && !explicit["workflow-parallel-branches"] &&
		cfg.Workflow != nil && cfg.Workflow.ParallelBranches != nil {
		*flags.WorkflowParallelBranches = *cfg.Workflow.ParallelBranches
	}
	if live := cfg.LiveCompact; live != nil {
		if flags.LiveCompactMode != nil && live.Mode != nil && !explicit["live-compact-mode"] {
			*flags.LiveCompactMode = strings.TrimSpace(*live.Mode)
		}
		if flags.LiveCompactKeepRounds != nil && live.KeepRounds != nil && !explicit["live-compact-keep-rounds"] {
			*flags.LiveCompactKeepRounds = *live.KeepRounds
		}
		// No CLI flag: the tail budget is node tuning, like the fold budget.
		if flags.LiveCompactKeepTailTokens != nil && live.KeepTailTokens != nil {
			*flags.LiveCompactKeepTailTokens = *live.KeepTailTokens
		}
		if flags.LiveCompactMinBlockTokens != nil && live.MinBlockTokens != nil && !explicit["live-compact-min-block-tokens"] {
			*flags.LiveCompactMinBlockTokens = *live.MinBlockTokens
		}
		// These two have no CLI flag: they are tuning knobs for a node's
		// config.json, not something to carry on every command line.
		if flags.LiveCompactMinBodyBytes != nil && live.MinBodyBytes != nil {
			*flags.LiveCompactMinBodyBytes = *live.MinBodyBytes
		}
		if flags.LiveCompactMaxDriftMessages != nil && live.MaxDriftMessages != nil {
			*flags.LiveCompactMaxDriftMessages = *live.MaxDriftMessages
		}
		if flags.LiveCompactRailTokens != nil && live.RailTokens != nil {
			*flags.LiveCompactRailTokens = *live.RailTokens
		}
		// target_tokens 已并入 keep_tail_tokens（两者是同一个数：折叠一直折到
		// 保护区边缘）。旧配置只在没写 keep_tail_tokens 时按别名生效一次，并把
		// 这件事打进日志 —— 静默忽略会改变线上折叠深度却不留任何线索。
		if live.TargetTokens != nil {
			switch {
			case live.KeepTailTokens == nil:
				if flags.LiveCompactKeepTailTokens != nil {
					*flags.LiveCompactKeepTailTokens = *live.TargetTokens
				}
				log.Printf("[live-compact] target_tokens is deprecated; using %d as keep_tail_tokens", *live.TargetTokens)
			case *live.KeepTailTokens != *live.TargetTokens:
				log.Printf("[live-compact] target_tokens is deprecated and ignored: keep_tail_tokens=%d wins over target_tokens=%d", *live.KeepTailTokens, *live.TargetTokens)
			}
		}
		if flags.LiveCompactMinFoldBytes != nil && live.MinFoldBytes != nil {
			*flags.LiveCompactMinFoldBytes = *live.MinFoldBytes
		}
		if flags.LiveCompactMaxFoldBytes != nil && live.MaxFoldBytes != nil {
			*flags.LiveCompactMaxFoldBytes = *live.MaxFoldBytes
		}
		if flags.LiveCompactLargeBlockTokens != nil && live.LargeBlockTokens != nil {
			*flags.LiveCompactLargeBlockTokens = *live.LargeBlockTokens
		}
		if flags.LiveCompactPrefixGuard != nil && live.PrefixGuard != nil {
			*flags.LiveCompactPrefixGuard = *live.PrefixGuard
		}
		if flags.LiveCompactPrefixUnsafeModels != nil && live.PrefixUnsafeModels != nil {
			*flags.LiveCompactPrefixUnsafeModels = live.PrefixUnsafeModels
		}
		if flags.LiveCompactColdFold != nil && live.ColdFold != nil {
			*flags.LiveCompactColdFold = *live.ColdFold
		}
		if flags.LiveCompactColdRailTokens != nil && live.ColdRailTokens != nil {
			*flags.LiveCompactColdRailTokens = *live.ColdRailTokens
		}
		if flags.LiveCompactCacheTTLSeconds != nil && live.CacheTTLSeconds != nil {
			*flags.LiveCompactCacheTTLSeconds = *live.CacheTTLSeconds
		}
	}
	// Channels 与 router 无关，必须在那条提前 return 之前落地。
	if err := applyFeishuConfig(cfg, explicit, flags); err != nil {
		return err
	}
	router := cfg.Router
	if task := cfg.Task; task != nil {
		if flags.TaskAgent != nil && task.Agent != nil {
			*flags.TaskAgent = strings.TrimSpace(*task.Agent)
		}
		if flags.TaskModel != nil && task.Model != nil {
			*flags.TaskModel = strings.TrimSpace(*task.Model)
		}
	}
	if router == nil {
		return nil
	}
	setRouterString(flags.RouterMode, router.Mode, explicit["router-mode"], "router.mode")
	setRouterString(flags.RouterAgent, router.Agent, explicit["router-agent"], "router.agent")
	setRouterString(flags.RouterModel, router.Model, explicit["router-model"], "router.model")
	setRouterString(flags.RouterEffort, router.Effort, explicit["router-effort"], "router.effort")
	if flags.RouterTurnTimeout != nil && !explicit["router-turn-timeout"] {
		value, err := parseStartupDuration("router.turn_timeout", router.TurnTimeout)
		if err != nil {
			return err
		}
		if value != nil {
			*flags.RouterTurnTimeout = *value
		}
	}
	if flags.RouterIdleClose != nil && !explicit["router-idle-close"] {
		value, err := parseStartupDuration("router.idle_close", router.IdleClose)
		if err != nil {
			return err
		}
		if value != nil {
			*flags.RouterIdleClose = *value
		}
	}
	return nil
}

func setRouterString(dst *string, value *string, explicit bool, field string) {
	if dst == nil || value == nil || explicit {
		return
	}
	*dst = strings.TrimSpace(*value)
}

// parseStartupDuration 接受 Go duration 字符串（"20s"、"30m"）。
// 空值 = 未配置，返回 nil 让下游用默认值。
func parseStartupDuration(field string, value *string) (*time.Duration, error) {
	if value == nil {
		return nil, nil
	}
	text := strings.TrimSpace(*value)
	if text == "" {
		return nil, nil
	}
	parsed, err := time.ParseDuration(text)
	if err != nil {
		return nil, fmt.Errorf("config %s=%q: %w", field, text, err)
	}
	return &parsed, nil
}

// routerSupervision 解出 config.json 的 router.supervision 段。缺省返回空值，
// 由 app/kanban 归一化成 off + 默认预算（2 次重试/节点、6 个动作/小时）。
func routerSupervision(cfg startupConfig) (mode string, maxRetriesPerNode, maxActionsPerRun, maxActionsPerHour, quotaHoldSeconds int) {
	if cfg.Router == nil || cfg.Router.Supervision == nil {
		return "", 0, 0, 0, 0
	}
	sup := cfg.Router.Supervision
	if sup.Mode != nil {
		mode = strings.TrimSpace(*sup.Mode)
	}
	if sup.MaxRetriesPerNode != nil {
		maxRetriesPerNode = *sup.MaxRetriesPerNode
	}
	if sup.MaxActionsPerRun != nil {
		maxActionsPerRun = *sup.MaxActionsPerRun
	}
	if sup.MaxActionsPerHour != nil {
		maxActionsPerHour = *sup.MaxActionsPerHour
	}
	if sup.QuotaHoldSeconds != nil {
		quotaHoldSeconds = *sup.QuotaHoldSeconds
	}
	return mode, maxRetriesPerNode, maxActionsPerRun, maxActionsPerHour, quotaHoldSeconds
}

// routerRoots 把 config.json 的 roots 覆盖表原样交给 app 归一化。
// flags 没有 roots（按项目开关不适合命令行长期携带）；空表返回 nil。
func routerRoots(cfg startupConfig) map[string]string {
	if cfg.Router == nil || len(cfg.Router.Roots) == 0 {
		return nil
	}
	return cfg.Router.Roots
}

func firstBool(values ...*bool) *bool {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// liveCompactHarnessOverrides 把 `live_compact.harness.<name>` 转成 fold 内核的
// 覆盖表。`make build` 装的是本命令（不是 server/cmd/mindfs-server），所以这条
// 转换必须落在这里：少了它，harness 段会被解析后静默丢掉，Codex 只会按节点值折叠
// （实测症状是 codex 请求一路 gate=below-rail，胶囊永远 0 条）。
func liveCompactHarnessOverrides(cfg startupConfig) map[string]app.LiveCompactHarnessOverride {
	if cfg.LiveCompact == nil || len(cfg.LiveCompact.Harness) == 0 {
		return nil
	}
	out := make(map[string]app.LiveCompactHarnessOverride, len(cfg.LiveCompact.Harness))
	for name, h := range cfg.LiveCompact.Harness {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		keepTail := intValue(h.KeepTailTokens)
		if h.TargetTokens != nil && h.KeepTailTokens == nil {
			keepTail = intValue(h.TargetTokens)
			log.Printf("[live-compact] harness %s target_tokens is deprecated; using %d as keep_tail_tokens", key, keepTail)
		}
		out[key] = app.LiveCompactHarnessOverride{
			Enabled:          h.Enabled,
			KeepRounds:       intValue(h.KeepRounds),
			KeepTailTokens:   keepTail,
			MinBlockTokens:   intValue(h.MinBlockTokens),
			MinBodyBytes:     intValue(h.MinBodyBytes),
			RailTokens:       intValue(h.RailTokens),
			MinFoldBytes:     intValue(h.MinFoldBytes),
			MaxFoldBytes:     intValue(h.MaxFoldBytes),
			LargeBlockTokens: intValue(h.LargeBlockTokens),
			ColdFold:         h.ColdFold,
			ColdRailTokens:   intValue(h.ColdRailTokens),
			CacheTTLSeconds:  intValue(h.CacheTTLSeconds),
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func intValue(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// sessionHygieneOptions 把 `session_hygiene` 段转成 app 的可导入结构。
// 不写这一段 = 全默认（特性开启）；写 enabled=false 才关。
func sessionHygieneOptions(cfg startupConfig) app.SessionHygieneOptions {
	hygiene := cfg.SessionHygiene
	if hygiene == nil {
		return app.SessionHygieneOptions{}
	}
	opts := app.SessionHygieneOptions{
		Enabled:        hygiene.Enabled,
		ActiveSeconds:  hoursToSeconds(hygiene.ActiveHours),
		ContextPercent: intValue(hygiene.ContextPercent),
		OverLineTurns:  hygieneOverLineTurns("", hygiene.OverLineTurns, hygiene.HintTurns),
		IdleGapSeconds: minutesToSeconds(hygiene.IdleGapMinutes),
	}
	if hygiene.ContextTokens != nil {
		log.Printf("[session-hygiene] context_tokens is deprecated and ignored: the threshold is context_percent (percent of the context window)")
	}
	if len(hygiene.Harness) > 0 {
		opts.Harnesses = make(map[string]app.SessionHygieneHarnessOverride, len(hygiene.Harness))
		for name, h := range hygiene.Harness {
			key := strings.ToLower(strings.TrimSpace(name))
			if key == "" {
				continue
			}
			if h.ContextTokens != nil {
				log.Printf("[session-hygiene] harness %s context_tokens is deprecated and ignored: use context_percent", key)
			}
			opts.Harnesses[key] = app.SessionHygieneHarnessOverride{
				ActiveSeconds:  hoursToSeconds(h.ActiveHours),
				ContextPercent: intValue(h.ContextPercent),
				OverLineTurns:  hygieneOverLineTurns(key, h.OverLineTurns, h.HintTurns),
				IdleGapSeconds: minutesToSeconds(h.IdleGapMinutes),
			}
		}
	}
	return opts
}

// worktreeOptions 把 `worktree` 段转成 app 的可导入结构。零值是默认（开启）。
func worktreeOptions(cfg startupConfig) app.WorktreeOptions {
	if cfg.Worktree == nil {
		return app.WorktreeOptions{}
	}
	return app.WorktreeOptions{
		AutoFinish:           cfg.Worktree.AutoFinish,
		SweepIntervalMinutes: intValue(cfg.Worktree.SweepIntervalMinutes),
	}
}

// sessionMaintenanceOptions 把 `session_maintenance` 段转成 app 的可导入结构。
func sessionMaintenanceOptions(cfg startupConfig) app.SessionMaintenanceOptions {
	if cfg.SessionMaintenance == nil {
		return app.SessionMaintenanceOptions{}
	}
	return app.SessionMaintenanceOptions{
		Enabled:              cfg.SessionMaintenance.Enabled,
		SweepIntervalMinutes: intValue(cfg.SessionMaintenance.SweepIntervalMinutes),
		KeepBackups:          cfg.SessionMaintenance.KeepBackups,
	}
}

// updateAutoInstall 读 update.auto_install。没写这段、或写了 false，一律关闭 ——
// 见 startupUpdateConfig 上关于「为什么默认必须关」的那段。
func updateAutoInstall(cfg startupConfig) bool {
	if cfg.Update == nil || cfg.Update.AutoInstall == nil {
		return false
	}
	return *cfg.Update.AutoInstall
}

// hoursToSeconds 把可带小数的时长折成秒；<=0 视为未配置。
func hoursToSeconds(hours *float64) int {
	if hours == nil || *hours <= 0 {
		return 0
	}
	return int(*hours * 3600)
}

func minutesToSeconds(minutes *int) int {
	if minutes == nil || *minutes <= 0 {
		return 0
	}
	return *minutes * 60
}

func startBackgroundProcess(logPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := rotateLogIfNeeded(logPath, maxLogSizeBytes, maxLogBackups); err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = append(cmd.Environ(), daemonEnvKey+"=1")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	configureBackgroundCommand(cmd)
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return err
	}
	return logFile.Close()
}

// hygieneOverLineTurns 读新键，旧键 hint_turns 只在新键缺席时按别名生效并留日志。
// scope 为空表示全局段，非空表示某个 harness 覆盖段 —— 日志里要能分清是哪一行。
func hygieneOverLineTurns(scope string, turns, legacy *int) int {
	value := intValue(turns)
	if legacy == nil || (turns != nil && *turns != *legacy) {
		return value
	}
	if turns == nil {
		log.Printf("[session-hygiene] %shint_turns is deprecated; using %d as over_line_turns", hygieneScopeLabel(scope), *legacy)
	}
	return *legacy
}

func hygieneScopeLabel(scope string) string {
	if scope == "" {
		return ""
	}
	return "harness " + scope + " "
}
