package kanban

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type projectVerifyIdentity struct {
	Task, Run, Node, Worktree, Path, Branch, Commit, Check string
	Revision                                               int
	Source                                                 string `json:",omitempty"`
}

func projectVerifyResolve(ctx context.Context, store *TaskStore, task Task, run *Runflow, check, baseline string) (projectVerifyIdentity, error) {
	var id projectVerifyIdentity
	if store == nil || run == nil || run.TaskID != task.ID || task.RootID != store.root.ID {
		return id, errors.New("invalid verification task/run")
	}
	if check != "git-diff-check" && check != "go-test" && check != "browser" && check != "main-git-diff-check" && check != "main-go-test" {
		return id, errors.New("unknown verification check")
	}
	current, err := store.RunflowForTask(ctx, task.ID)
	if err != nil || current == nil || current.ID != run.ID || current.Revision != run.Revision {
		return id, errors.New("run changed")
	}
	stored, err := store.GetTask(ctx, task.ID)
	if err != nil || stored.RootID != task.RootID || stored.WorktreePath != task.WorktreePath {
		return id, errors.New("task changed")
	}
	resolvePath := func(p, node, wt, expectedBranch string) (projectVerifyIdentity, error) {
		base, e := CaptureProjectDeliveryBaseline(ctx, p)
		if e != nil || !base.Git || base.Dirty || filepath.Clean(base.Root) != filepath.Clean(p) || base.Commit == "" {
			return id, errors.New("verification requires clean Git workspace")
		}
		branch, e := projectBaselineGit(ctx, p, "rev-parse", "--abbrev-ref", "HEAD")
		if e != nil {
			return id, errors.New("cannot determine Git branch")
		}
		branchName := strings.TrimSpace(string(branch))
		if branchName == "" || (expectedBranch != "" && branchName != expectedBranch) {
			return id, errors.New("verification branch changed")
		}
		return projectVerifyIdentity{Task: task.ID, Run: run.ID, Node: node, Worktree: wt, Path: p, Branch: branchName, Commit: base.Commit, Check: check, Revision: run.Revision}, nil
	}
	source, err := (projectManagement{Check: check, Baseline: baseline}).verifyBaseline()
	if err != nil {
		return id, err
	}
	if source != "task" {
		commit, err := resolveProjectVerifyCommit(ctx, store.root.RootPath, source)
		if err != nil {
			return id, err
		}
		id = projectVerifyIdentity{Task: task.ID, Run: run.ID, Worktree: "project-root", Path: store.root.RootPath, Commit: commit, Check: check, Revision: run.Revision, Source: source}
		if source == "main" {
			id.Branch = "main"
		}
		return id, nil
	}
	nodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return id, err
	}
	entries, err := store.ListWorktreeEntries(ctx, task.ID)
	if err != nil {
		return id, err
	}
	main := &routerReadTarget{root: store.root.RootPath, auth: RouterReadAuthorization{RootID: task.RootID, RootPath: store.root.RootPath}}
	var matched []projectVerifyIdentity
	bound := 0
	for _, node := range nodes {
		if node.WorktreeID != "" || node.WorktreePath != "" || node.WorktreeBranch != "" {
			bound++
		}
		for _, entry := range entries {
			if entry.RunflowNodeID != node.ID || entry.WorktreeID != node.WorktreeID || entry.Path != node.WorktreePath || entry.Branch != node.WorktreeBranch || entry.State != WorktreeStateActive || entry.Path == "" {
				continue
			}
			target, e := projectWorktreeTarget(ctx, store, main, task.ID, entry.WorktreeID)
			if e != nil || target.root != filepath.Clean(entry.Path) {
				continue
			}
			resolved, e := resolvePath(target.root, node.ID, entry.WorktreeID, entry.Branch)
			if e != nil {
				continue
			}
			matched = append(matched, resolved)
		}
	}
	if bound != len(matched) {
		return id, errors.New("node worktree is unavailable or ambiguous")
	}
	if len(matched) == 0 {
		for _, n := range nodes {
			if n.WorktreeID != "" || n.WorktreePath != "" || n.WorktreeBranch != "" {
				return id, errors.New("node worktree is unavailable")
			}
		}
		if task.WorktreePath != "" {
			target, e := projectWorktreeTarget(ctx, store, main, task.ID, "")
			if e != nil {
				return id, e
			}
			return resolvePath(target.root, "", "primary", task.WorktreeBranch)
		}
		return resolvePath(store.root.RootPath, "", "project-root", "")
	}
	if len(matched) != 1 {
		return id, errors.New("verification requires one current-run worktree")
	}
	return matched[0], nil
}
func (id projectVerifyIdentity) stamp() string {
	// main-* already names the source. Preserve stamps approved on the actual
	// main branch before source selection was added.
	if strings.HasPrefix(id.Check, "main-") && id.Source == "main" {
		id.Source = ""
	}
	b, _ := json.Marshal(id)
	hash := sha256.Sum256(b)
	return id.Commit + ":" + hex.EncodeToString(hash[:])
}
func projectVerifyStamp(ctx context.Context, store *TaskStore, task Task, run *Runflow, check, baseline string) (string, error) {
	id, err := projectVerifyResolve(ctx, store, task, run, check, baseline)
	if err != nil {
		return "", err
	}
	return id.stamp(), nil
}

type verifyOutput struct {
	b         bytes.Buffer
	truncated bool
}

func (w *verifyOutput) Write(p []byte) (int, error) {
	n := len(p)
	if n > 32768-w.b.Len() {
		w.truncated = true
	}
	if w.b.Len() < 32768 {
		_, _ = w.b.Write(p[:min(len(p), 32768-w.b.Len())])
	}
	return n, nil
}
func runProjectVerification(ctx context.Context, store *TaskStore, task Task, run *Runflow, check, baseline, stamp string) (map[string]any, error) {
	id, err := projectVerifyResolve(ctx, store, task, run, check, baseline)
	if err != nil {
		return nil, err
	}
	if stamp == "" || stamp != id.stamp() {
		return nil, errors.New("verification stamp changed")
	}
	started := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	temp, err := os.MkdirTemp("", "mindfs-verify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temp)
	src := filepath.Join(temp, "src")
	if err = os.Mkdir(src, 0700); err != nil {
		return nil, err
	}
	if err = projectVerifySnapshot(ctx, id.Path, id.Commit, src); err != nil {
		return nil, err
	}
	current, err := projectVerifyStamp(ctx, store, task, run, check, baseline)
	if err != nil || current != stamp {
		return nil, errors.New("verification source changed")
	}
	if id.Source == "" {
		id.Source = "task"
	}
	if check == "browser" {
		result, e := runProjectBrowser(ctx, src)
		if e != nil {
			clean, redacted := projectVerifyRedactOutput(e.Error(), temp, id.Path)
			result = map[string]any{"state": "error", "error": clean, "redacted": redacted, "truncated": false, "passed": false}
		} else {
			result["scope"] = "rendered offline DOM only; no business assertions"
		}
		result["baseline"] = id.Source
		result["check"] = check
		result["commit"] = id.Commit
		result["branch"] = id.Branch
		result["worktree"] = id.Worktree
		result["started_at"] = started.Format(time.RFC3339Nano)
		result["finished_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		if _, ok := result["truncated"]; !ok {
			result["truncated"] = false
		}
		if _, ok := result["redacted"]; !ok {
			result["redacted"] = false
		}
		return result, nil
	}
	args := []string{"--unshare-all", "--die-with-parent", "--new-session", "--ro-bind", "/usr/bin", "/usr/bin", "--ro-bind", "/usr/lib", "/usr/lib", "--ro-bind", "/usr/include", "/usr/include", "--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--dev", "/dev", "--size", "536870912", "--tmpfs", "/tmp", "--ro-bind", src, "/src", "--chdir", "/src", "--clearenv", "--setenv", "PATH", "/usr/bin:/bin", "--setenv", "HOME", "/tmp", "--setenv", "GOPROXY", "off", "--setenv", "GOSUMDB", "off", "--setenv", "GOTOOLCHAIN", "local", "--setenv", "GOCACHE", "/tmp/cache", "--setenv", "GOMODCACHE", "/tmp/mod"}
	var command []string
	parentCommit := ""
	if check == "go-test" || check == "main-go-test" {
		root := runtime.GOROOT()
		if !filepath.IsAbs(root) {
			return nil, errors.New("Go installation unavailable")
		}
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{"bin/go", "src/runtime", "pkg/tool"} {
			if _, err = os.Stat(filepath.Join(root, name)); err != nil {
				return nil, err
			}
		}
		args = append(args, "--ro-bind", root, "/goroot", "--setenv", "GOROOT", "/goroot")
		command = []string{"/goroot/bin/go", "test", "./..."}
	} else {
		parent, e := verifyGitValue(ctx, id.Path, "rev-parse", "--verify", id.Commit+"^1")
		if e != nil {
			return nil, errors.New("git-diff-check requires a parent commit")
		}
		parentCommit = parent
		previous := filepath.Join(temp, "previous")
		if e = os.Mkdir(previous, 0700); e != nil {
			return nil, e
		}
		if e = projectVerifySnapshot(ctx, id.Path, parent, previous); e != nil {
			return nil, e
		}
		args = append(args, "--ro-bind", previous, "/previous")
		// Git --no-index exits 1 for ordinary differences. Distinguish that
		// result from an outer sandbox launcher failing with the same exit code.
		command = []string{"/usr/bin/sh", "-c", `/usr/bin/git diff --no-index --check -- /previous /src; code=$?; if [ "$code" = 1 ]; then exit 81; fi; exit "$code"`}

	}
	args = append(args, command...)
	cmd := exec.CommandContext(ctx, "/usr/bin/prlimit", append([]string{"--as=8589934592", "--fsize=134217728", "--nproc=1024", "--", "/usr/bin/bwrap"}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LC_ALL=C"}
	output := &verifyOutput{}
	cmd.Stdout = output
	cmd.Stderr = output
	err = cmd.Run()
	exitCode := 0
	var processExit *exec.ExitError
	if errors.As(err, &processExit) {
		exitCode = processExit.ExitCode()
	}
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if check == "git-diff-check" || check == "main-git-diff-check" {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 81 && output.b.Len() == 0 {
			exitCode = 1
			err = nil
		}
	}
	raw := output.b.String()
	if output.truncated {
		if i := strings.LastIndexByte(raw, '\n'); i >= 0 {
			raw = raw[:i+1]
		} else {
			raw = ""
		}
	}
	clean, redacted := projectVerifyRedactOutput(raw, temp, id.Path)
	result := map[string]any{"baseline": id.Source, "check": check, "commit": id.Commit, "branch": id.Branch, "worktree": id.Worktree, "started_at": started.Format(time.RFC3339Nano), "finished_at": time.Now().UTC().Format(time.RFC3339Nano), "output": clean, "truncated": output.truncated, "redacted": redacted, "passed": err == nil}
	if timedOut {
		result["timed_out"] = true
	}
	if parentCommit != "" {
		result["base_commit"] = parentCommit
		result["scope"] = "whitespace errors introduced by the current commit compared with its first parent"
	}
	if check == "go-test" || check == "main-go-test" {
		result["dependency_mode"] = "offline_empty_cache"
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			result["exit_code"] = exit.ExitCode()
			return result, nil
		}
		safeError, errorRedacted := projectVerifyRedactOutput(fmt.Sprintf("verification sandbox: %v", err), temp, id.Path)
		result["error"] = safeError
		result["redacted"] = redacted || errorRedacted
		return result, nil
	}
	result["exit_code"] = exitCode
	return result, nil
}

var _ io.Writer = (*verifyOutput)(nil)

func projectVerifyRedactOutput(raw string, privatePaths ...string) (string, bool) {
	changed := false
	for _, p := range privatePaths {
		if p != "" && strings.Contains(raw, p) {
			raw = strings.ReplaceAll(raw, p, "[workspace]")
			changed = true
		}
	}
	// Never expose a partial PEM block when a process stops mid-output.
	for offset := 0; offset < len(raw); {
		rel := strings.Index(raw[offset:], "-----BEGIN ")
		if rel < 0 {
			break
		}
		at := offset + rel
		tail := raw[at:]
		lineEnd := strings.IndexByte(tail, '\n')
		if lineEnd < 0 {
			lineEnd = len(tail)
		}
		header := tail[:lineEnd]
		end := strings.Replace(header, "-----BEGIN ", "-----END ", 1)
		if strings.Contains(header, "PRIVATE KEY-----") && !strings.Contains(tail, end) {
			raw = raw[:at] + "[REDACTED]"
			changed = true
			break
		}
		offset = at + len("-----BEGIN ")
	}
	result, redacted := redactRouterReadContent(raw)
	return result, changed || redacted
}
