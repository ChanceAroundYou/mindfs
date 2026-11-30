//go:build windows

package acp

import (
	"bufio"
	"context"
	"io"
	"os/exec"
	"sync"
)

// startTerminalLoginProcess uses plain pipes on Windows. `agy acp --login`
// device-code output is plain text; ConPTY would only add terminal emulation
// that MindFS does not consume. Interactive TUI prompts are not supported by
// this path (see docs/superpowers/plans/2026-11-30-acp-terminal-auth-login.md).
func startTerminalLoginProcess(ctx context.Context, command string, args []string, env map[string]string, cwd string) (terminalLoginStream, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	configureProcessCommand(cmd, env)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return terminalLoginStream{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdout.Close()
		return terminalLoginStream{}, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		return terminalLoginStream{}, err
	}

	lines := make(chan string, 32)
	var readers sync.WaitGroup
	scan := func(reader io.Reader) {
		defer readers.Done()
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 64*1024)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}
	readers.Add(2)
	go scan(stdout)
	go scan(stderr)
	go func() {
		readers.Wait()
		close(lines)
	}()

	return terminalLoginStream{
		lines: lines,
		wait:  cmd.Wait,
		close: func() {
			_ = stdout.Close()
			_ = stderr.Close()
		},
	}, nil
}
