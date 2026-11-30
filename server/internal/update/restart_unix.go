//go:build !windows

package update

import (
	"fmt"
	"os/exec"
	"strings"
)

func restartSystemdUserUnit(unit string) error {
	cmd := exec.Command("systemctl", "--user", "restart", "--no-block", unit)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl --user restart %s: %w: %s", unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// startWindowsSelfRestart 在非 Windows 构建里不存在；这里给同一符号一个占位，
// 避免 restart.go 在交叉编译时被平台文件拆散。
func startWindowsSelfRestart(_ int, _ string, _ []string) error {
	return fmt.Errorf("windows self restart is not supported on this platform")
}
