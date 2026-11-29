//go:build windows

package update

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// startWindowsSelfRestart 起一个等待当前 PID 退出的 PowerShell，再用相同 exe+args
// 重新拉进程；不复制二进制、不改安装目录。
func startWindowsSelfRestart(currentPID int, exe string, args []string) error {
	quotedArgs := make([]string, 0, len(args))
	for _, arg := range args {
		quotedArgs = append(quotedArgs, psQuote(arg))
	}
	script := strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"$pidToWait = " + strconv.Itoa(currentPID),
		"$exe = " + psQuote(exe),
		"$argList = @(" + strings.Join(quotedArgs, ", ") + ")",
		"$env:MINDFS_INTERNAL_RESTART = '1'",
		"for ($i = 0; $i -lt 100; $i++) {",
		"  if (-not (Get-Process -Id $pidToWait -ErrorAction SilentlyContinue)) { break }",
		"  Start-Sleep -Milliseconds 200",
		"}",
		"Start-Process -FilePath $exe -ArgumentList $argList -WindowStyle Hidden",
	}, "; ")

	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	return cmd.Start()
}

func restartSystemdUserUnit(_ string) error {
	return fmt.Errorf("systemd restart is not supported on windows")
}
