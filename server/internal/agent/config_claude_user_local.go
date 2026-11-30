package agent

import (
	"os"
	"path/filepath"
	"strings"
)

// installedClaudePath 是 Claude Code 官方 Windows 安装器放置 claude.exe 的位置。
func installedClaudePath(userProfile string) string {
	return filepath.Join(strings.TrimSpace(userProfile), ".local", "bin", "claude.exe")
}

// preferWindowsUserLocalClaude 在 Windows 上把默认 claude 命令指向安装器实际落地的 exe。
//
// pc 节点的 mindfs 由 S4U 计划任务启动，只继承系统 PATH；官方安装器把 claude.exe 放在
// %USERPROFILE%\.local\bin，并只把该目录写进 HKCU PATH。探测阶段 exec.LookPath("claude")
// 因而报 "executable file not found in %PATH%"，claude 从 agent 列表里整个消失。
// 显式配置的命令不动；安装器文件不存在时保留原来的 PATH 写法。
func preferWindowsUserLocalClaude(cfg *Config, goos, userProfile string) {
	if cfg == nil || goos != "windows" || strings.TrimSpace(userProfile) == "" {
		return
	}
	installed := installedClaudePath(userProfile)
	info, err := os.Stat(installed)
	if err != nil || info.IsDir() {
		return
	}
	for i := range cfg.Agents {
		def := &cfg.Agents[i]
		if def.Name != "claude" || def.Protocol != ProtocolClaudeSDK {
			continue
		}
		switch strings.TrimSpace(def.Command) {
		case "", "claude", "claude.exe":
			def.Command = installed
		}
	}
}

func userProfileDir() string {
	if value := strings.TrimSpace(os.Getenv("USERPROFILE")); value != "" {
		return value
	}
	home, _ := os.UserHomeDir()
	return home
}
