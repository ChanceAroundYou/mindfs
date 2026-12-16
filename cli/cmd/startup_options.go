package main

import (
	"log"
	"os"
	"os/exec"
	"strings"

	"mindfs/server/app"
)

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

// updateSources 读 update.release_base / update.raw_base。没配 = 空串，
// update.Service 回落到 GitHub；见 server/internal/update/source.go。
func updateSources(cfg startupConfig) (releaseBase, rawBase string) {
	if cfg.Update == nil {
		return "", ""
	}
	if cfg.Update.ReleaseBase != nil {
		releaseBase = strings.TrimSpace(*cfg.Update.ReleaseBase)
	}
	if cfg.Update.RawBase != nil {
		rawBase = strings.TrimSpace(*cfg.Update.RawBase)
	}
	return releaseBase, rawBase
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
