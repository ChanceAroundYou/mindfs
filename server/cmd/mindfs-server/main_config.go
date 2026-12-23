package main

import (
	"fmt"
	"log"
	"strings"
	"time"

	"mindfs/server/internal/agent/fold"
)

func applyStartupConfig(cfg startupConfig, explicit map[string]bool, flags startupFlags) error {
	if flags.Addr != nil && cfg.Addr != nil && !explicit["addr"] {
		*flags.Addr = strings.TrimSpace(*cfg.Addr)
	}
	if flags.WebPush != nil {
		if value := firstBool(cfg.WebPush, cfg.WebPushFlag); value != nil && !explicit["web-push"] {
			*flags.WebPush = *value
		}
	}
	if flags.AgentConfig != nil && cfg.AgentConfig != nil && !explicit["agent-config"] {
		*flags.AgentConfig = strings.TrimSpace(*cfg.AgentConfig)
	}
	if flags.NotifyScript != nil && cfg.NotifyScript != nil && !explicit["notify-script"] {
		*flags.NotifyScript = strings.TrimSpace(*cfg.NotifyScript)
	}
	if flags.Role != nil && cfg.Role != nil && !explicit["role"] {
		*flags.Role = strings.TrimSpace(*cfg.Role)
	}
	if flags.WorkflowParallelMainTree != nil && !explicit["workflow-parallel-main-tree"] &&
		cfg.Workflow != nil && cfg.Workflow.ParallelMainTree != nil {
		*flags.WorkflowParallelMainTree = *cfg.Workflow.ParallelMainTree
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
		if flags.LiveCompactMinBodyBytes != nil && live.MinBodyBytes != nil {
			*flags.LiveCompactMinBodyBytes = *live.MinBodyBytes
		}
		if flags.LiveCompactMaxDriftMessages != nil && live.MaxDriftMessages != nil {
			*flags.LiveCompactMaxDriftMessages = *live.MaxDriftMessages
		}
		if flags.LiveCompactRailTokens != nil && live.RailTokens != nil {
			*flags.LiveCompactRailTokens = *live.RailTokens
		}
		// target_tokens 已并入 keep_tail_tokens；旧键只在没写新键时按别名生效。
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
	if task := cfg.Task; task != nil {
		if flags.TaskAgent != nil && task.Agent != nil {
			*flags.TaskAgent = strings.TrimSpace(*task.Agent)
		}
		if flags.TaskModel != nil && task.Model != nil {
			*flags.TaskModel = strings.TrimSpace(*task.Model)
		}
	}
	router := cfg.Router
	if router == nil {
		return nil
	}
	setRouterString(flags.RouterMode, router.Mode, explicit["router-mode"])
	setRouterString(flags.RouterAgent, router.Agent, explicit["router-agent"])
	setRouterString(flags.RouterModel, router.Model, explicit["router-model"])
	setRouterString(flags.RouterEffort, router.Effort, explicit["router-effort"])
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

func setRouterString(dst *string, value *string, explicit bool) {
	if dst == nil || value == nil || explicit {
		return
	}
	*dst = strings.TrimSpace(*value)
}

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

// routerSupervision 解出 config.json 的 router.supervision 段；缺省空值 = off。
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

// liveCompactHarnessOverrides reads live_compact.harness.<name> from config.json.
// Absent section means every harness runs the node configuration unchanged.
func liveCompactHarnessOverrides(cfg *startupConfig) map[string]fold.HarnessOverride {
	if cfg == nil || cfg.LiveCompact == nil || len(cfg.LiveCompact.Harness) == 0 {
		return nil
	}
	out := make(map[string]fold.HarnessOverride, len(cfg.LiveCompact.Harness))
	for name, h := range cfg.LiveCompact.Harness {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		out[key] = fold.HarnessOverride{
			Enabled:                h.Enabled,
			KeepRounds:             intValue(h.KeepRounds),
			KeepTailTokens:         intValue(h.KeepTailTokens),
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
