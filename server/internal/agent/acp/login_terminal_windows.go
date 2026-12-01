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
// prints the authorization URL and then reads the pasted code from stdin;
// MindFS forwards `session.login_input` through the stdin pipe. ConPTY would
// only add terminal emulation that MindFS does not consume.
func startTerminalLoginProcess(ctx context.Context, command string, args []string, env map[string]string, cwd string) (terminalLoginStream, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	configureProcessCommand(cmd, env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return terminalLoginStream{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return terminalLoginStream{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return terminalLoginStream{}, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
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

	var writeMu sync.Mutex
	return terminalLoginStream{
		lines: lines,
		// CUSTOM(G-TY): agy 在打印授权链接后等待用户粘贴授权码；管道没有终端
		// 行规程，直接追加 \n 作为回车。
		write: func(line string) error {
			writeMu.Lock()
			defer writeMu.Unlock()
			_, err := io.WriteString(stdin, line+"\n")
			return err
		},
		wait: cmd.Wait,
		close: func() {
			_ = stdin.Close()
			_ = stdout.Close()
			_ = stderr.Close()
		},
	}, nil
}
