//go:build !windows

package acp

import (
	"context"
	"strings"
	"testing"
	"time"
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
