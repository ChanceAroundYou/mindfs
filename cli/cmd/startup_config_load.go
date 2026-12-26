package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/app"
)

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
	// Keep remote grants in a separate config section: older daemons must
	// ignore them, not interpret them as same-node permissions.
	local := cfg.SessionLinks
	cfg.SessionLinks = nil
	for _, link := range local {
		if !link.ProjectBound() && link.FromNodeID == "" && link.ToNodeID == "" {
			cfg.SessionLinks = append(cfg.SessionLinks, link)
		}
	}
	for _, link := range cfg.ProjectSessionLinks {
		if !link.ValidProjectLink() {
			log.Print("[session-links] ignored incomplete project grant")
			continue
		}
		cfg.SessionLinks = append(cfg.SessionLinks, link)
	}
	for _, link := range cfg.RemoteSessionLinks {
		if link.ProjectBound() || link.FromNodeID == "" || link.ToNodeID == "" || link.FromNodeID == link.ToNodeID || link.ExpiresAt.IsZero() {
			log.Print("[session-links] ignored remote grant without distinct node IDs and expiry")
			continue
		}
		cfg.SessionLinks = append(cfg.SessionLinks, link)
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
