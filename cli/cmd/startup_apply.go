package main

import (
	"fmt"
	"log"
	"strings"
	"time"

	"mindfs/server/app"
)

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
	if flags.WorkflowParallelBranchLimit != nil && !explicit["workflow-parallel-branch-limit"] &&
		cfg.Workflow != nil && cfg.Workflow.ParallelBranchLimit != nil {
		*flags.WorkflowParallelBranchLimit = *cfg.Workflow.ParallelBranchLimit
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
		if flags.LiveCompactNetSavingsTokens != nil && live.NetSavingsTokens != nil {
			*flags.LiveCompactNetSavingsTokens = *live.NetSavingsTokens
		}
		if flags.LiveCompactBatchInterval != nil && live.BatchInterval != nil {
			*flags.LiveCompactBatchInterval = *live.BatchInterval
		}
		if flags.LiveCompactWindowTokens != nil && live.WindowTokens != nil {
			*flags.LiveCompactWindowTokens = *live.WindowTokens
		}
		if flags.LiveCompactFirstForward != nil && live.FirstForward != nil && !explicit["live-compact-first-forward"] {
			*flags.LiveCompactFirstForward = *live.FirstForward
		}
		if flags.LiveCompactFirstForwardMinBytes != nil && live.FirstForwardMinBytes != nil && !explicit["live-compact-first-forward-min-bytes"] {
			*flags.LiveCompactFirstForwardMinBytes = *live.FirstForwardMinBytes
		}
		if flags.LiveCompactFirstForwardMinSavings != nil && live.FirstForwardMinSavings != nil && !explicit["live-compact-first-forward-min-savings"] {
			*flags.LiveCompactFirstForwardMinSavings = *live.FirstForwardMinSavings
		}
	}
	// Channels 与 router 无关，必须在那条提前 return 之前落地。
	if err := applyFeishuConfig(cfg, explicit, flags); err != nil {
		return err
	}
	router := cfg.Router
	if flags.TaskRouterSelection != nil {
		selection, err := taskRouterSelection(router, explicit)
		if err != nil {
			return err
		}
		*flags.TaskRouterSelection = selection
	}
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
			Enabled:                h.Enabled,
			KeepRounds:             intValue(h.KeepRounds),
			KeepTailTokens:         keepTail,
			MinBlockTokens:         intValue(h.MinBlockTokens),
			MinBodyBytes:           intValue(h.MinBodyBytes),
			RailTokens:             intValue(h.RailTokens),
			MinFoldBytes:           intValue(h.MinFoldBytes),
			MaxFoldBytes:           intValue(h.MaxFoldBytes),
			LargeBlockTokens:       intValue(h.LargeBlockTokens),
			ColdFold:               h.ColdFold,
			ColdRailTokens:         intValue(h.ColdRailTokens),
			CacheTTLSeconds:        intValue(h.CacheTTLSeconds),
			NetSavingsTokens:       intValue(h.NetSavingsTokens),
			BatchInterval:          intValue(h.BatchInterval),
			WindowTokens:           intValue(h.WindowTokens),
			FirstForward:           h.FirstForward,
			FirstForwardMinBytes:   intValue(h.FirstForwardMinBytes),
			FirstForwardMinSavings: intValue(h.FirstForwardMinSavings),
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
