//go:build !windows

package acp

import (
	"context"
	"strings"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"
)

// CUSTOM(G-TY): pty.StartWithSize sets Setsid, then Go calls setpgid(0,0).
// A session leader gets EPERM from setpgid, which surfaces as
// "fork/exec <agy>: operation not permitted". This test must fail if the
// terminal-login path leaves Setpgid enabled on its SysProcAttr.
func TestStartTerminalLoginProcessAllowsPtySession(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stream, err := startTerminalLoginProcess(ctx, "sh", []string{"-c", "printf 'ok\\n'; sleep 0.2"}, nil, t.TempDir())
	if err != nil {
		t.Fatalf("start terminal login process: %v", err)
	}
	defer stream.close()

	select {
	case line, ok := <-stream.lines:
		if !ok || !strings.Contains(line, "ok") {
			t.Fatalf("unexpected terminal line: %q (open=%v)", line, ok)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for terminal output")
	}

	if err := stream.wait(); err != nil {
		t.Fatalf("terminal login process failed: %v", err)
	}
}

// CUSTOM(G-TY): agy acp --login 在打印授权链接后读取一行授权码。pty 必须支持
// 把 UI 提交的输入写回子进程，否则登录只能超时。
func TestStartTerminalLoginProcessWritesInput(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stream, err := startTerminalLoginProcess(ctx, "sh", []string{"-c", `IFS= read -r code; printf 'read:%s\n' "$code"`}, nil, t.TempDir())
	if err != nil {
		t.Fatalf("start terminal login process: %v", err)
	}
	defer stream.close()
	if stream.write == nil {
		t.Fatal("terminal login stream must expose stdin")
	}
	if err := stream.write("code-123"); err != nil {
		t.Fatalf("write login input: %v", err)
	}

	found := false
	for !found {
		select {
		case line, ok := <-stream.lines:
			if !ok {
				t.Fatal("stream closed before the child echoed the input")
			}
			found = strings.Contains(line, "read:code-123")
		case <-ctx.Done():
			t.Fatal("timed out waiting for the child to read input")
		}
	}
	if err := stream.wait(); err != nil {
		t.Fatalf("terminal login process failed: %v", err)
	}
}

func TestLoginWithTerminalAcceptsPastedCode(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	script := `printf 'Open this link in a browser to log in with Google:\n\n  https://accounts.google.com/o/oauth2/auth?state=abc\n\nThen paste the authorization code, or the full URL of the page you land on, and press Enter:\n'; IFS= read -r code; [ "$code" = "code-123" ]`
	notices := make(chan types.LoginNotice, 64)
	done := make(chan error, 1)
	go func() {
		done <- loginWithTerminal(ctx, terminalLoginOptions{
			AgentName: "antigravity",
			Command:   "sh",
			Args:      []string{"-c", script},
		}, func(notice types.LoginNotice) {
			notices <- notice
		})
	}()

	loginID := ""
	for loginID == "" {
		select {
		case notice := <-notices:
			if notice.InputRequired && notice.LoginID != "" {
				loginID = notice.LoginID
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for the authorization prompt")
		}
	}
	if err := SubmitTerminalLoginInput(loginID, "code-123"); err != nil {
		t.Fatalf("submit authorization code: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("login process rejected the submitted code: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for the login process to finish")
	}
}
