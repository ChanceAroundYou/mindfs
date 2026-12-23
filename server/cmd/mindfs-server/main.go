package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/app"
	"mindfs/server/internal/config"
)

var version = "dev"

func main() {
	addr := flag.String("addr", "127.0.0.1:7331", "listen address")
	webPushFlag := flag.Bool("web-push", true, "enable PWA Web Push notifications")
	configFlag := flag.String("config", "", "mindfs startup config file; defaults to <config-dir>/config.json when present. Command-line flags override file values")
	agentConfigFlag := flag.String("agent-config", "", "extra agents.json file")
	notifyScriptFlag := flag.String("notify-script", "", "executable script for notification events; receives JSON payload on stdin")
	roleFlag := flag.String("role", "", "node role: control (default, serves UI + control plane) or worker (data plane only)")
	routerModeFlag := flag.String("router-mode", "", "task router mode: off (default), shadow, route, coordinate")
	routerAgentFlag := flag.String("router-agent", "", "task router agent name (default claude)")
	routerModelFlag := flag.String("router-model", "", "task router model; empty = agent default")
	routerEffortFlag := flag.String("router-effort", "", "task router effort level (default low)")
	routerTurnTimeoutFlag := flag.Duration("router-turn-timeout", 0, "task router turn timeout, e.g. 90s (default 90s)")
	routerIdleCloseFlag := flag.Duration("router-idle-close", 0, "close idle router sessions after this duration, e.g. 30m (default 30m)")
	workflowParallelMainTreeFlag := flag.Bool("workflow-parallel-main-tree", true, "run tasks without independent worktrees in parallel on the shared main tree")
	liveCompactModeFlag := flag.String("live-compact-mode", "", "context live-compact mode: off (default), shadow (measure only), on")
	liveCompactKeepRoundsFlag := flag.Int("live-compact-keep-rounds", 0, "newest completed tool rounds kept verbatim (default 3)")
	liveCompactKeepTailTokens := 0
	liveCompactMinBlockTokensFlag := flag.Int("live-compact-min-block-tokens", 0, "minimum estimated tokens for a tool result to be folded (default 2000)")
	liveCompactMinBodyBytes := 0
	liveCompactMaxDriftMessages := 0
	// Rail gate and fold budget (design §12.6). 只由 config.json 填充，没有 CLI flag。
	liveCompactRailTokens := 0
	liveCompactMinFoldBytes := 0
	liveCompactMaxFoldBytes := 0
	liveCompactLargeBlockTokens := 0
	// 前缀闸门与冷缓存择时没有 CLI flag：只由 config.json 的 live_compact 段填充。
	// 初值就是默认值（都开），配置文件存在时覆盖它。
	liveCompactPrefixGuard := true
	var liveCompactPrefixUnsafeModels []string
	liveCompactColdFold := true
	liveCompactColdRailTokens := 0
	liveCompactCacheTTLSeconds := 0
	liveCompactNetSavingsTokens := 0
	liveCompactBatchInterval := 0
	liveCompactWindowTokens := 0
	liveCompactFirstForwardFlag := flag.Bool("live-compact-first-forward", true, "enable the first-forward compaction pass (default true)")
	liveCompactFirstForwardMinBytesFlag := flag.Int("live-compact-first-forward-min-bytes", 0, "minimum tool output bytes eligible for first-forward compaction (default 4096)")
	liveCompactFirstForwardMinSavingsFlag := flag.Int("live-compact-first-forward-min-savings", 0, "minimum bytes saved by a first-forward compaction (default 1024)")
	// 任务派发默认 Agent/模型，只走 config.json（task 段），没有 CLI flag。
	taskAgent, taskModel := "", ""
	routerSupervisionMode, routerSupervisionRetries, routerSupervisionRunActions, routerSupervisionActions, routerSupervisionQuotaHold := "", 0, 0, 0, 0
	flag.Parse()
	explicitFlags := visitedFlags(flag.CommandLine)
	startupCfg, startupSel, startupStore, err := loadStartupConfig(*configFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	if err := applyStartupConfig(startupCfg, explicitFlags, startupFlags{
		Addr:                              addr,
		WebPush:                           webPushFlag,
		AgentConfig:                       agentConfigFlag,
		NotifyScript:                      notifyScriptFlag,
		Role:                              roleFlag,
		RouterMode:                        routerModeFlag,
		RouterAgent:                       routerAgentFlag,
		RouterModel:                       routerModelFlag,
		RouterEffort:                      routerEffortFlag,
		RouterTurnTimeout:                 routerTurnTimeoutFlag,
		RouterIdleClose:                   routerIdleCloseFlag,
		WorkflowParallelMainTree:          workflowParallelMainTreeFlag,
		LiveCompactMode:                   liveCompactModeFlag,
		LiveCompactKeepRounds:             liveCompactKeepRoundsFlag,
		LiveCompactKeepTailTokens:         &liveCompactKeepTailTokens,
		LiveCompactMinBlockTokens:         liveCompactMinBlockTokensFlag,
		LiveCompactMinBodyBytes:           &liveCompactMinBodyBytes,
		LiveCompactMaxDriftMessages:       &liveCompactMaxDriftMessages,
		LiveCompactRailTokens:             &liveCompactRailTokens,
		LiveCompactMinFoldBytes:           &liveCompactMinFoldBytes,
		LiveCompactMaxFoldBytes:           &liveCompactMaxFoldBytes,
		LiveCompactLargeBlockTokens:       &liveCompactLargeBlockTokens,
		LiveCompactPrefixGuard:            &liveCompactPrefixGuard,
		LiveCompactPrefixUnsafeModels:     &liveCompactPrefixUnsafeModels,
		LiveCompactColdFold:               &liveCompactColdFold,
		LiveCompactColdRailTokens:         &liveCompactColdRailTokens,
		LiveCompactCacheTTLSeconds:        &liveCompactCacheTTLSeconds,
		LiveCompactNetSavingsTokens:       &liveCompactNetSavingsTokens,
		LiveCompactBatchInterval:          &liveCompactBatchInterval,
		LiveCompactWindowTokens:           &liveCompactWindowTokens,
		LiveCompactFirstForward:           liveCompactFirstForwardFlag,
		LiveCompactFirstForwardMinBytes:   liveCompactFirstForwardMinBytesFlag,
		LiveCompactFirstForwardMinSavings: liveCompactFirstForwardMinSavingsFlag,
		TaskAgent:                         &taskAgent,
		TaskModel:                         &taskModel,
	}); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	routerSupervisionMode, routerSupervisionRetries, routerSupervisionRunActions, routerSupervisionActions, routerSupervisionQuotaHold = routerSupervision(startupCfg)
	nodeID, nodeName := startupNodeIdentity(startupCfg)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	startupReady := make(chan struct{})
	var readyOnce sync.Once
	onReady := func() {
		readyOnce.Do(func() {
			if startupStore != nil {
				if err := startupStore.MarkGood(startupSel.Name); err != nil {
					log.Printf("[profile] mark good %q: %v", startupSel.Name, err)
				}
			}
			close(startupReady)
		})
	}
	err = app.Start(ctx, *addr, app.StartOptions{
		Version:                            version,
		Args:                               os.Args[1:],
		Profile:                            startupSel,
		OnReady:                            onReady,
		AgentConfigPath:                    *agentConfigFlag,
		WebPushEnabled:                     *webPushFlag,
		NotifyScript:                       *notifyScriptFlag,
		Role:                               *roleFlag,
		NodeID:                             nodeID,
		NodeName:                           nodeName,
		RouterMode:                         *routerModeFlag,
		RouterAgent:                        *routerAgentFlag,
		RouterModel:                        *routerModelFlag,
		RouterEffort:                       *routerEffortFlag,
		RouterTurnTimeout:                  *routerTurnTimeoutFlag,
		RouterIdleClose:                    *routerIdleCloseFlag,
		RouterRoots:                        routerRoots(startupCfg),
		RouterSupervisionMode:              routerSupervisionMode,
		RouterSupervisionMaxRetriesPerNode: routerSupervisionRetries,
		RouterSupervisionMaxActionsPerRun:  routerSupervisionRunActions,
		RouterSupervisionMaxActionsPerHour: routerSupervisionActions,
		RouterSupervisionQuotaHoldSeconds:  routerSupervisionQuotaHold,
		TaskAgent:                          taskAgent,
		TaskModel:                          taskModel,
		WorkflowParallelMainTree:           *workflowParallelMainTreeFlag,
		LiveCompactMode:                    *liveCompactModeFlag,
		LiveCompactKeepRounds:              *liveCompactKeepRoundsFlag,
		LiveCompactKeepTailTokens:          liveCompactKeepTailTokens,
		LiveCompactMinBlockTokens:          *liveCompactMinBlockTokensFlag,
		LiveCompactMinBodyBytes:            liveCompactMinBodyBytes,
		LiveCompactMaxDriftMessages:        liveCompactMaxDriftMessages,
		LiveCompactRailTokens:              liveCompactRailTokens,
		LiveCompactMinFoldBytes:            liveCompactMinFoldBytes,
		LiveCompactMaxFoldBytes:            liveCompactMaxFoldBytes,
		LiveCompactLargeBlockTokens:        liveCompactLargeBlockTokens,
		LiveCompactPrefixGuard:             &liveCompactPrefixGuard,
		LiveCompactPrefixUnsafeModels:      liveCompactPrefixUnsafeModels,
		LiveCompactColdFold:                &liveCompactColdFold,
		LiveCompactColdRailTokens:          liveCompactColdRailTokens,
		LiveCompactCacheTTLSeconds:         liveCompactCacheTTLSeconds,
		LiveCompactNetSavingsTokens:        liveCompactNetSavingsTokens,
		LiveCompactBatchInterval:           liveCompactBatchInterval,
		LiveCompactWindowTokens:            liveCompactWindowTokens,
		LiveCompactFirstForward:            liveCompactFirstForwardFlag,
		LiveCompactFirstForwardMinBytes:    *liveCompactFirstForwardMinBytesFlag,
		LiveCompactFirstForwardMinSavings:  *liveCompactFirstForwardMinSavingsFlag,
		LiveCompactHarnesses:               liveCompactHarnessOverrides(&startupCfg),
	})
	if err != nil {
		select {
		case <-startupReady:
		default:
			err = serverFailBoot(startupStore, startupSel, err)
		}
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}

type startupConfig struct {
	Addr         *string `json:"addr"`
	WebPush      *bool   `json:"webPush"`
	WebPushFlag  *bool   `json:"web-push"`
	AgentConfig  *string `json:"agent-config"`
	NotifyScript *string `json:"notify-script"`
	// Role 决定这台机器提不提供控制面与前端；worker 只提供数据面。
	// 不配置 = control = 改造前的行为。
	Role   *string              `json:"role"`
	Router *startupRouterConfig `json:"router"`
	// Node 是本机身份。不配置 = 主控 home/主控；缺省规则与 CLI 入口共用
	// app.resolveNodeIdentity，两个二进制读同一份 config.json。
	Node *startupNodeConfig `json:"node"`
	// Task 是新任务派发默认 Agent/模型的节点本地配置。只走 config.json。
	Task     *startupTaskConfig     `json:"task"`
	Workflow *startupWorkflowConfig `json:"workflow"`
	// LiveCompact 是节点本地的上下文活压缩配置。不配置 = off。
	LiveCompact *startupLiveCompactConfig `json:"live_compact"`
}

type startupWorkflowConfig struct {
	ParallelMainTree *bool `json:"parallel_main_tree"`
}

// startupNodeConfig 是本机在节点表与前端里的身份（node.id/node.name）。
// 缺省不写文件，由 app 侧补：主控 home/主控，边缘取 control_sync.instance_id。
type startupNodeConfig struct {
	ID   *string `json:"id"`
	Name *string `json:"name"`
}

func startupNodeIdentity(cfg startupConfig) (string, string) {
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

type startupLiveCompactConfig struct {
	Mode             *string `json:"mode"`
	KeepRounds       *int    `json:"keep_rounds"`
	KeepTailTokens   *int    `json:"keep_tail_tokens"`
	MinBlockTokens   *int    `json:"min_block_tokens"`
	MinBodyBytes     *int    `json:"min_body_bytes"`
	MaxDriftMessages *int    `json:"max_drift_messages"`
	// Rail gate and fold budget (design §12.6). No CLI flags: node tuning
	// knobs, not something to carry on every command line.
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
	PrefixGuard            *bool    `json:"prefix_guard"`
	PrefixUnsafeModels     []string `json:"prefix_unsafe_models"`
	ColdFold               *bool    `json:"cold_fold"`
	ColdRailTokens         *int     `json:"cold_rail_tokens"`
	CacheTTLSeconds        *int     `json:"cache_ttl_seconds"`
	NetSavingsTokens       *int     `json:"net_savings_tokens"`
	BatchInterval          *int     `json:"batch_interval"`
	WindowTokens           *int     `json:"window_tokens"`
	FirstForward           *bool    `json:"first_forward"`
	FirstForwardMinBytes   *int     `json:"first_forward_min_bytes"`
	FirstForwardMinSavings *int     `json:"first_forward_min_savings"`
	// Harness 按 harness 覆盖上面的策略（`live_compact.harness.codex.*`）。
	// 只走 config.json：这是节点调参，不是每条命令都要带的东西。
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

type startupTaskConfig struct {
	Agent *string `json:"agent"`
	Model *string `json:"model"`
}

type startupRouterConfig struct {
	Mode        *string           `json:"mode"`
	Agent       *string           `json:"agent"`
	Model       *string           `json:"model"`
	Effort      *string           `json:"effort"`
	TurnTimeout *string           `json:"turn_timeout"`
	IdleClose   *string           `json:"idle_close"`
	Roots       map[string]string `json:"roots"`
	// Supervision 是主动监管（S0 观测 / S1 影子 / S2 有限执行）。只走 config.json。
	Supervision *startupRouterSupervisionConfig `json:"supervision"`
}

type startupRouterSupervisionConfig struct {
	Mode              *string `json:"mode"`
	MaxRetriesPerNode *int    `json:"max_retries_per_node"`
	MaxActionsPerRun  *int    `json:"max_actions_per_run"`
	MaxActionsPerHour *int    `json:"max_actions_per_hour"`
	QuotaHoldSeconds  *int    `json:"quota_hold_seconds"`
}

type startupFlags struct {
	Addr         *string
	WebPush      *bool
	AgentConfig  *string
	NotifyScript *string
	Role         *string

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
}

func loadStartupConfig(path string) (startupConfig, profile.Selection, *profile.Store, error) {
	explicit := strings.TrimSpace(path) != ""
	selected := strings.TrimSpace(path)
	var sel profile.Selection
	var store *profile.Store
	if explicit {
		dir := filepath.Dir(selected)
		sel = profile.Selection{
			ConfigPath: selected,
			Dir:        dir,
			StateDir:   dir,
			TokenDir:   dir,
			Source:     profile.SourceExplicit,
			Explicit:   true,
		}
	} else {
		// 与主二进制共用 internal/profile：active-profile > 旧 config.json（迁移为
		// default）> 默认路径。两个二进制必须对同一 active profile 得到同一路径。
		dir, err := config.MindFSConfigDir()
		if err != nil {
			return startupConfig{}, profile.Selection{}, nil, fmt.Errorf("resolve config dir: %w", err)
		}
		store = profile.NewStore(dir)
		if stale := store.CheckPendingStale(time.Now(), 0); stale != "" {
			if target, rbErr := store.Rollback(); rbErr != nil {
				log.Printf("[profile] pending profile %q stale, rollback failed: %v", stale, rbErr)
			} else if target != "" {
				log.Printf("[profile] pending profile %q timed out; rolled back to %q", stale, target)
			}
		}
		boot, err := store.ResolveForBoot("")
		if err != nil {
			return startupConfig{}, profile.Selection{}, store, err
		}
		if boot.RolledBackFrom != "" {
			log.Printf("[profile] profile %q invalid; rolled back to %q", boot.RolledBackFrom, boot.Name)
		}
		sel = boot.Selection
		if err := store.MarkBootAttempt(sel.Name); err != nil {
			log.Printf("[profile] mark boot attempt %q: %v", sel.Name, err)
		}
	}
	payload, err := os.ReadFile(sel.ConfigPath)
	if errors.Is(err, os.ErrNotExist) {
		// 显式 -config 指到不存在的文件仍然报错：那是操作失误，值得看见。
		// 缺省路径下的文件不存在是常态（大多数机器是单节点，没有 config.json）。
		if !explicit {
			return startupConfig{}, sel, store, nil
		}
		return startupConfig{}, sel, store, fmt.Errorf("read config %s: %w", sel.ConfigPath, err)
	}
	if err != nil {
		return startupConfig{}, sel, store, serverFailBoot(store, sel, fmt.Errorf("read config %s: %w", sel.ConfigPath, err))
	}
	if err := profile.ValidateFile(sel.ConfigPath); err != nil {
		return startupConfig{}, sel, store, serverFailBoot(store, sel, err)
	}
	var cfg startupConfig
	if err := json.Unmarshal(payload, &cfg); err != nil {
		return startupConfig{}, sel, store, serverFailBoot(store, sel, fmt.Errorf("decode config %s: %w", sel.ConfigPath, err))
	}
	return cfg, sel, store, nil
}

// serverFailBoot 与 cli 的启动失败语义一致：MarkFailure → Rollback，错误里带目标。
func serverFailBoot(store *profile.Store, sel profile.Selection, cause error) error {
	if store == nil || sel.Explicit {
		return cause
	}
	_ = store.MarkFailure(sel.Name, cause)
	target, err := store.Rollback()
	if err != nil || target == "" {
		return cause
	}
	return fmt.Errorf("%w（已回退到 profile %q，修复后重启）", cause, target)
}

func visitedFlags(flags *flag.FlagSet) map[string]bool {
	visited := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})
	return visited
}
