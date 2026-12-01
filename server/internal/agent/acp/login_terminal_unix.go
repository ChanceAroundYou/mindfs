//go:build !windows

package acp

import (
	"bufio"
	"context"
	"os/exec"
	"sync"

	"github.com/creack/pty"
)

const (
	terminalLoginRows = 24
	terminalLoginCols = 120
)

func configureTerminalLoginProcess(cmd *exec.Cmd, env map[string]string) {
	configureProcessCommand(cmd, env)
	if cmd.SysProcAttr == nil {
		return
	}
	// CUSTOM(G-TY): pty.StartWithSize 会设置 Setsid/Setctty；Go 在 setsid 之后
	// 还会执行 setpgid(0,0)，而新会话首进程调用 setpgid 会返回 EPERM，表现为
	// "fork/exec ...: operation not permitted"。Setsid 已经让子进程成为新进程组
	// 的组长，清掉 Setpgid 不影响 killProcessTree 的 -pid 语义。
	cmd.SysProcAttr.Setpgid = false
	cmd.SysProcAttr.Pgid = 0
}

func startTerminalLoginProcess(ctx context.Context, command string, args []string, env map[string]string, cwd string) (terminalLoginStream, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	configureTerminalLoginProcess(cmd, env)

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: terminalLoginRows, Cols: terminalLoginCols})
	if err != nil {
		return terminalLoginStream{}, err
	}

	var closeOnce sync.Once
	closePTY := func() { closeOnce.Do(func() { _ = ptmx.Close() }) }
	var writeMu sync.Mutex
	lines := make(chan string, 32)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(ptmx)
		scanner.Buffer(make([]byte, 4096), 64*1024)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()

	return terminalLoginStream{
		lines: lines,
		// CUSTOM(G-TY): agy 在打印授权链接后等待用户粘贴授权码；写回 pty 主端
		// 等价于在终端里输入一行并回车。
		write: func(line string) error {
			writeMu.Lock()
			defer writeMu.Unlock()
			_, err := ptmx.Write([]byte(line + "\n"))
			return err
		},
		wait: func() error {
			err := cmd.Wait()
			closePTY()
			return err
		},
		close: closePTY,
	}, nil
}
