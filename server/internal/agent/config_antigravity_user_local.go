package agent

import (
	"os"
	"path/filepath"
	"strings"
)

// installedAntigravityPath 是 Antigravity CLI 官方 Windows 安装器放置 agy.exe 的位置。
// 安装脚本把 TARGET_DIR 写成 %LOCALAPPDATA%\agy\bin。
func installedAntigravityPath(localAppData string) string {
	return filepath.Join(strings.TrimSpace(localAppData), "agy", "bin", "agy.exe")
}

// preferWindowsUserLocalAntigravity 在 Windows 上把默认 agy 命令指向安装器实际落地的 exe。
//
// 与 claude 同一个问题：pc / hasee 的 mindfs 由 S4U 计划任务启动，只继承系统 PATH；
// Antigravity CLI 安装器把 agy.exe 放在 %LOCALAPPDATA%\agy\bin 并只写 HKCU PATH。
// 探测阶段 exec.LookPath("agy") 因而找不到它，antigravity 从 agent 列表里整个消失。
// 显式配置的命令不动；安装器文件不存在时保留原来的 PATH 写法。
func preferWindowsUserLocalAntigravity(cfg *Config, goos, localAppData string) {
	if cfg == nil || goos != "windows" || strings.TrimSpace(localAppData) == "" {
		return
	}
	installed := installedAntigravityPath(localAppData)
	info, err := os.Stat(installed)
	if err != nil || info.IsDir() {
		return
	}
	for i := range cfg.Agents {
		def := &cfg.Agents[i]
		if def.Name != "antigravity" {
			continue
		}
		switch strings.TrimSpace(def.Command) {
		case "", "agy", "agy.exe":
			def.Command = installed
		}
	}
}

func localAppDataDir() string {
	return strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
}
