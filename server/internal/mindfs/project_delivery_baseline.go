package mindfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// ProjectDeliveryBaseline is the Git identity that reviewers and closeout can
// bind to. Non-Git workspaces have Git=false and retain their existing flow.
type ProjectDeliveryBaseline struct {
	ReportID      string `json:"report_id,omitempty"`
	ReportDigest  string `json:"report_digest,omitempty"`
	DeliveryFiles string `json:"delivery_files,omitempty"`
	Inputs        string `json:"inputs,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Branch        string `json:"branch,omitempty"`
	DirectReply   bool   `json:"direct_reply,omitempty"`
	DirectDigest  string `json:"direct_digest,omitempty"`
	DirectFiles   string `json:"direct_files,omitempty"`
	NonfileDigest string `json:"nonfile_digest,omitempty"`
	Git           bool   `json:"git"`
	Root          string `json:"root,omitempty"`
	Commit        string `json:"commit,omitempty"`
	Dirty         bool   `json:"dirty,omitempty"`
}

func projectBaselineGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.fsmonitor=false", "--no-optional-locks"}, args...)...)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return bytes.TrimSpace(out), nil
}

// CaptureProjectDeliveryBaseline returns the commit and clean/dirty state of
// the actual workspace. A Git error is not silently treated as a non-Git root.
func CaptureProjectDeliveryBaseline(ctx context.Context, path string) (ProjectDeliveryBaseline, error) {
	return captureProjectGitIdentity(ctx, path, true)
}

func captureOwnerEvidenceGitBaseline(ctx context.Context, path string) (ProjectDeliveryBaseline, error) {
	baseline, err := CaptureProjectDeliveryBaseline(ctx, path)
	if err != nil {
		return baseline, errors.New("project delivery: owner inspection Git baseline unavailable")
	}
	if !baseline.Git {
		return baseline, errors.New("project delivery: owner inspection requires a task Git root")
	}
	if filepath.Clean(path) != filepath.Clean(baseline.Root) {
		return baseline, errors.New("project delivery: owner inspection task Git root mismatch")
	}
	if baseline.Dirty {
		return baseline, errors.New("project delivery: task Git root has uncommitted or untracked changes; for a new scoped check of explicitly listed files, use project_review(delivery_files=...) when its scope is eligible; do not replay an existing review")
	}
	return baseline, nil
}

func captureProjectGitIdentity(ctx context.Context, path string, wholeTree bool) (ProjectDeliveryBaseline, error) {
	if strings.TrimSpace(path) == "" {
		return ProjectDeliveryBaseline{}, errors.New("project delivery: workspace required")
	}
	root, err := projectBaselineGit(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return ProjectDeliveryBaseline{}, nil
		}
		return ProjectDeliveryBaseline{}, err
	}
	head, err := projectBaselineGit(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return ProjectDeliveryBaseline{}, err
	}
	if !wholeTree {
		return ProjectDeliveryBaseline{Git: true, Root: string(root), Commit: string(head)}, nil
	}
	status, err := projectBaselineGit(ctx, path, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return ProjectDeliveryBaseline{}, err
	}
	return ProjectDeliveryBaseline{Git: true, Root: string(root), Commit: string(head), Dirty: len(status) > 0}, nil
}

// VerifyProjectDeliveryBaseline rejects dirty or changed Git workspaces. The
// expected baseline must be persisted with review evidence, not reconstructed
// from the current workspace at acceptance time.
func VerifyProjectDeliveryBaseline(ctx context.Context, path string, expected ProjectDeliveryBaseline) error {
	if expected.DirectReply && !expected.Git && expected.DirectDigest != "" && expected.NonfileDigest != "" && expected.DirectFiles == "" && expected.Scope == "" && expected.Root == path {
		// The approved historical reply is bound by its exchange digest, never by unrelated Git state.
		return nil
	}
	if expected.Scope != "" {
		return verifyScopedProjectDeliveryBaseline(ctx, path, expected)
	}
	current, err := CaptureProjectDeliveryBaseline(ctx, path)
	if err != nil {
		return err
	}
	if current.Git != expected.Git {
		return errors.New("project delivery: workspace Git identity changed; re-review required")
	}
	if !current.Git {
		return nil
	}
	if expected.Dirty || current.Dirty {
		return errors.New("project delivery: workspace has uncommitted changes; commit and re-review required")
	}
	if current.Root != expected.Root || current.Commit != expected.Commit || expected.Commit == "" {
		return errors.New("project delivery: commit or workspace changed; re-review required")
	}
	return nil
}
