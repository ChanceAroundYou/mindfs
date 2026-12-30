package kanban

import (
	"context"
	"encoding/hex"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
)

// The two original main-* checks are aliases. No user input is interpreted
// as a ref expression, local path, command or remote deployment name.
func (m projectManagement) verifyBaseline() (string, error) {
	name := m.Baseline
	if strings.HasPrefix(m.Check, "main-") {
		if name != "" && name != "main" {
			return "", ErrProjectActionSubmitInvalid
		}
		return "main", nil
	}
	switch name {
	case "", "task":
		return "task", nil
	case "main", "deployed":
		return name, nil
	}
	if !projectVerifyCommitID(name) {
		return "", errors.New("baseline requires task, main, deployed or a full commit ID")
	}
	return strings.ToLower(name), nil
}

func projectVerifyCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func projectBuiltRevision(info *debug.BuildInfo) string {
	var rev, modified, vcs string
	if info == nil {
		return ""
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		case "vcs":
			vcs = s.Value
		}
	}
	if vcs != "git" || modified != "false" || !projectVerifyCommitID(rev) {
		return ""
	}
	return rev
}

func verifyGitEnv() []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "LC_ALL=C", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1"}
}

func verifyGitValue(ctx context.Context, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/git", append([]string{"-C", path}, args...)...)
	cmd.Env = verifyGitEnv()
	raw, err := cmd.Output()
	return strings.TrimSpace(string(raw)), err
}

func resolveProjectVerifyCommit(ctx context.Context, dir, baseline string) (string, error) {
	root, err := verifyGitValue(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil || filepath.Clean(root) != filepath.Clean(dir) {
		return "", errors.New("verification requires a project Git root")
	}
	ref := baseline
	switch baseline {
	case "main":
		ref = "refs/heads/main"
	case "deployed":
		info, _ := debug.ReadBuildInfo()
		ref = projectBuiltRevision(info)
		if ref == "" {
			return "", errors.New("local MindFS build lacks a clean Git revision, supply a verified full commit ID")
		}
	default:
		if !projectVerifyCommitID(ref) {
			return "", ErrProjectActionSubmitInvalid
		}
	}
	commit, err := verifyGitValue(ctx, dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil || !projectVerifyCommitID(commit) || baseline != "main" && commit != ref {
		return "", errors.New("verification commit unavailable in project repository")
	}
	return commit, nil
}
