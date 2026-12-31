package mindfs

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Only a captured, authorised text file crosses the process boundary. Neither
// the project nor the caller's home, credentials or environment are mounted.
var errSnapshotIsolation = errors.New("isolated file check unavailable (Linux bubblewrap required)")

func checkTextSnapshot(ctx context.Context, command, text string, validate func() error) (string, error) {
	if runtime.GOOS != "linux" || validate == nil {
		return "", errSnapshotIsolation
	}
	if err := validate(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd, err := snapshotCommand(ctx, command, text)
	if err != nil {
		return "", err
	}
	return runSnapshot(ctx, cancel, cmd, command, text, validate)
}

func snapshotCommand(ctx context.Context, command, text string) (*exec.Cmd, error) {
	var binary, script string
	switch command {
	case "wc -w", "wc -c":
		binary = "wc"
		script = "/wc " + command[3:] + " < /input"
	case "git hash-object":
		binary, script = "git", "/git hash-object --stdin < /input"
	case "git diff --check":
		// --no-index sets bit 0 for a difference from the empty file. Bit 1
		// indicates whitespace errors. Never return the affected lines.
		binary, script = "git", `/git diff --no-index --check -- /dev/null /input >/dev/null
case $? in 0|1) echo clean;; 2|3) echo whitespace_errors;; *) exit 1;; esac`
	default:
		return nil, ErrProjectActionSubmitInvalid
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", "--unshare-all", "--new-session", "--die-with-parent", "--clearenv", "--setenv", "LC_ALL", "C",
		"--ro-bind", "/usr/lib", "/usr/lib", "--symlink", "usr/lib", "/lib", "--ro-bind-try", "/usr/lib64", "/usr/lib64", "--symlink", "usr/lib64", "/lib64",
		"--ro-bind", "/bin/sh", "/bin/sh", "--ro-bind", "/usr/bin/"+binary, "/"+binary, "--dev", "/dev",
		"--ro-bind-data", "0", "/input", "--remount-ro", "/", "--chdir", "/", "--", "/bin/sh", "-c", script)
	cmd.Dir = "/"
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Stdin = strings.NewReader(text)
	return cmd, nil
}

func runSnapshot(ctx context.Context, cancel context.CancelFunc, cmd *exec.Cmd, command, text string, validate func() error) (string, error) {
	var out bytes.Buffer
	cmd.Stdout = &projectCheckBoundedWriter{out: &out, remaining: 256}
	if err := cmd.Start(); err != nil {
		return "", errSnapshotIsolation
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTicker(100 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case err := <-done:
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if err != nil || out.Len() == 0 {
				return "", errSnapshotIsolation
			}
			if err := validate(); err != nil {
				return "", err
			}
			return marshalRouterToolJSON(map[string]string{"check": command, "version": projectPayloadHash(text), "result": strings.TrimSpace(out.String()), "scope": "file_snapshot"})
		case <-timer.C:
			if err := validate(); err != nil {
				cancel()
				<-done
				return "", err
			}
		}
	}
}
