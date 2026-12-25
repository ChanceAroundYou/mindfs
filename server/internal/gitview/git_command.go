package gitview

import (
	"context"
	"os/exec"
	"time"
)

func newGitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	configureGitCommand(cmd)
	return cmd
}

const (
	windowsGitCreateNewProcessGroup  = uint32(0x00000200)
	windowsGitCreateDefaultErrorMode = uint32(0x04000000)
	windowsGitCreateNoWindow         = uint32(0x08000000)
)

func windowsGitCreationFlags() uint32 {
	return windowsGitCreateNewProcessGroup | windowsGitCreateDefaultErrorMode | windowsGitCreateNoWindow
}

// runGitQuiet executes an optional Git probe without logging expected misses.
// Callers use it for metadata that may legitimately be absent, such as an
// unconfigured upstream branch.
func runGitQuiet(ctx context.Context, dir string, args ...string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	cmd := newGitCommand(ctx, append([]string{"-C", dir}, args...)...)
	return cmd.Output()
}
