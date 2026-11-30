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

func startTerminalLoginProcess(ctx context.Context, command string, args []string, env map[string]string, cwd string) (terminalLoginStream, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	configureProcessCommand(cmd, env)

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: terminalLoginRows, Cols: terminalLoginCols})
	if err != nil {
		return terminalLoginStream{}, err
	}

	var closeOnce sync.Once
	closePTY := func() { closeOnce.Do(func() { _ = ptmx.Close() }) }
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
		wait: func() error {
			err := cmd.Wait()
			closePTY()
			return err
		},
		close: closePTY,
	}, nil
}
