package app

import (
	"strings"

	"mindfs/server/internal/api/usecase"
)

// 提示阈值按活跃时间和窗口比例计算，不派发压缩命令。
const (
	defaultHygieneActiveSeconds  = 3600
	defaultHygieneContextPercent = 70
	defaultHygieneIdleGapSeconds = 1800
)

// sessionHygieneConfigFromOptions 是 StartOptions -> usecase.HygieneConfig 的
// 唯一转换点：默认值只在这里补，tracker 与前端拿到的都是补全后的值。
func sessionHygieneConfigFromOptions(opts SessionHygieneOptions) usecase.HygieneConfig {
	cfg := usecase.HygieneConfig{
		Enabled:        true,
		ActiveSeconds:  defaultHygieneActiveSeconds,
		ContextPercent: defaultHygieneContextPercent,
		IdleGapSeconds: defaultHygieneIdleGapSeconds,
	}
	if opts.Enabled != nil {
		cfg.Enabled = *opts.Enabled
	}
	if opts.ActiveSeconds > 0 {
		cfg.ActiveSeconds = opts.ActiveSeconds
	}
	if opts.ContextPercent > 0 {
		cfg.ContextPercent = opts.ContextPercent
	}
	if opts.IdleGapSeconds > 0 {
		cfg.IdleGapSeconds = opts.IdleGapSeconds
	}
	// 百分比阈值本身跨 harness 成立（各自按自己的窗口算），所以不再给 Codex
	// 单独的内置绝对阈值 —— 那正是「同一策略在两种窗口上含义不同」的来源。
	for name, override := range opts.Harnesses {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		if cfg.Harness == nil {
			cfg.Harness = map[string]usecase.HygieneConfig{}
		}
		merged := cfg.Harness[key]
		if override.ActiveSeconds > 0 {
			merged.ActiveSeconds = override.ActiveSeconds
		}
		if override.ContextPercent > 0 {
			merged.ContextPercent = override.ContextPercent
		}
		if override.IdleGapSeconds > 0 {
			merged.IdleGapSeconds = override.IdleGapSeconds
		}
		cfg.Harness[key] = merged
	}
	return cfg
}
