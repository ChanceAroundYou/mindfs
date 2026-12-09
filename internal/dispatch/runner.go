package dispatch

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
)

// ExecRunner is the production Runner. It never uses a shell: argv is passed
// as a list, and the prompt travels through stdin so it cannot be parsed as a
// flag or split by the shell.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, spec RunSpec) RunResult {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	if spec.Dir != "" {
		cmd.Dir = spec.Dir
	}
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := RunResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
			res.Err = err
		}
	}
	return res
}
