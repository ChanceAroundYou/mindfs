//go:build windows

package update

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
)

const windowsRestartOutputLimit = 4096

// startWindowsSelfRestart 起一个等待当前 PID 退出的 PowerShell，再用相同 exe+args
// 重新拉进程；不复制二进制、不改安装目录。
//
// 同步执行是为了把 PowerShell 的失败（尤其是「超时后旧 PID 仍在」）带回调用方：
// 只有确认旧进程已经退出，脚本才会走到 Start-Process。输出只保留有限长度，且
// 脚本本身不回显参数，不会把命令行里的 token 写进错误或日志。
func startWindowsSelfRestart(currentPID int, exe string, args []string) error {
	script := windowsRestartScript(currentPID, exe, args)
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Run(); err != nil {
		text := strings.TrimSpace(output.String())
		if len(text) > windowsRestartOutputLimit {
			text = text[:windowsRestartOutputLimit] + "...(truncated)"
		}
		if text == "" {
			return fmt.Errorf("windows self restart failed: %w", err)
		}
		return fmt.Errorf("windows self restart failed: %w; powershell output: %s", err, text)
	}
	return nil
}

func restartSystemdUserUnit(_ string) error {
	return fmt.Errorf("systemd restart is not supported on windows")
}
