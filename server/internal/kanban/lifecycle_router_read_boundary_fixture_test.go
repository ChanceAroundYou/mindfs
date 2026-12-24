package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type lcReadFixture struct {
	rootPath  string
	taskID    string
	projectID string
	store     *TaskStore
	brief     *SituationBrief
	env       *routerToolEnv
	reader    *fakeTranscriptReader
	boundary  RouterReadBoundary
	clock     time.Time
	commit2   string
}

func newLCReadFixture(t *testing.T) *lcReadFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GIT_AUTHOR_NAME", "Router LC Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "router-lc@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Router LC Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "router-lc@example.invalid")

	store, _, run, root := newWorkflowCommentFixture(t, "task-lc-read", "run-lc-read", WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "实现并自检"}}},
	})
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-lc-node")
	task, err := store.GetTask(context.Background(), "task-lc-read")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	brief := briefFor(t, store, task.ID)
	reader := &fakeTranscriptReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-lc-node": {{Type: "text", Text: "授权会话内容：构建完成，测试通过"}},
	}}
	clock := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	boundary := RouterReadBoundary{
		Authorization: RouterReadAuthorization{
			Authorized: true,
			ActorID:    "router-lc",
			ProjectID:  "project-lc",
			RootID:     root.ID,
			RootPath:   root.RootPath,
			TaskID:     task.ID,
			ExpiresAt:  clock.Add(time.Hour),
		},
		Capability: RouterReadCapability{
			Adapter:                  "claude-code",
			Verified:                 true,
			VerifiedAt:               clock,
			ToolPolicyEnforced:       true,
			WorkingDirectoryIsolated: true,
			BuiltinToolsDisabled:     true,
			ExternalToolsDisabled:    true,
		},
		Now: func() time.Time { return clock },
	}
	env := &routerToolEnv{store: store, brief: brief, transcripts: reader, readBoundary: &boundary}
	f := &lcReadFixture{
		rootPath: root.RootPath, taskID: task.ID, projectID: "project-lc",
		store: store, brief: brief, env: env, reader: reader, boundary: boundary, clock: clock,
	}
	f.prepareWorkspace(t)
	return f
}

func (f *lcReadFixture) cloneEnv() *routerToolEnv {
	env := *f.env
	boundary := f.boundary
	env.readBoundary = &boundary
	return &env
}

func (f *lcReadFixture) prepareWorkspace(t *testing.T) {
	t.Helper()
	write := func(rel, body string) {
		path := filepath.Join(f.rootPath, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	write(".gitignore", ".mindfs/\nlogs/\n.env*\nsecrets/\nlinked\ndocs/link.txt\ndocs/blob.bin\ndocs/auth.json\ndocs/id_rsa\ndocs/key.pem\ndocs/.env.local\n")
	write("docs/guide.md", "Hello authorized boundary\nSecond line.\n")
	write("docs/notes.md", "Safe notes initial\n")
	write("docs/big.txt", strings.Repeat("0123456789abcdef", 200))
	write("src/app.txt", "line one\nline two\n")
	write("src/commit.txt", "commit one line\n")
	write("src/big.txt", "tracked big initial\n")
	write("logs/app.log", "head-log-marker\n"+strings.Repeat("x", 500)+"\ntail-log-marker\n")
	write("logs/secure.log", "token=logsupersecret123456\n")
	write(".env", "API_KEY=dotenvsecret123456\n")
	write("docs/.env.local", "LOCAL_SECRET=localenvsecret123456\n")
	write("secrets/token.txt", "project-secret-file\n")
	write("docs/auth.json", `{"token":"authjsonsecret123456"}`)
	write("docs/id_rsa", "not-a-real-key\n")
	write("docs/key.pem", "not-a-real-pem\n")
	if err := os.WriteFile(filepath.Join(f.rootPath, "docs", "blob.bin"), []byte{0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatalf("write blob: %v", err)
	}

	lcGit(t, f.rootPath, "init", "-q")
	lcGit(t, f.rootPath, "add", "--", ".gitignore", "docs/guide.md", "docs/notes.md", "docs/big.txt", "src/app.txt", "src/commit.txt", "src/big.txt")
	lcGit(t, f.rootPath, "commit", "-q", "-m", "initial fixture")
	write("src/commit.txt", "commit one line\ncommit two line\n")
	lcGit(t, f.rootPath, "add", "--", "src/commit.txt")
	lcGit(t, f.rootPath, "commit", "-q", "-m", "second fixture commit")
	f.commit2 = strings.TrimSpace(lcGit(t, f.rootPath, "rev-parse", "HEAD"))

	write("src/app.txt", "line one\nline two\nline three\n")
	write("src/big.txt", "tracked big initial\n"+strings.Repeat("0123456789abcdef\n", 1500))

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside-root-content\n"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(f.rootPath, "docs", "escape.txt")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if err := os.Symlink(filepath.Join(f.rootPath, "docs"), filepath.Join(f.rootPath, "linked")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	if err := os.Symlink(f.rootPath, filepath.Join(outsideDir, "root-link")); err != nil {
		t.Fatalf("symlink root: %v", err)
	}
	if err := os.Symlink(filepath.Join(f.rootPath, "logs", "app.log"), filepath.Join(f.rootPath, "logs", "link.log")); err != nil {
		t.Fatalf("symlink log: %v", err)
	}
}

func lcGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Router LC Test", "-c", "user.email=router-lc@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func lcCall(t *testing.T, env *routerToolEnv, name string, args any) (string, error) {
	t.Helper()
	var spec *RouterToolSpec
	for _, candidate := range env.tools() {
		if candidate.Name == name {
			copied := candidate
			spec = &copied
		}
	}
	if spec == nil {
		t.Fatalf("router tool %q is not exposed", name)
	}
	if spec.Class != RouterToolRead || spec.Mutability != RouterToolReadOnly {
		t.Fatalf("router tool %q class=%v mutability=%v, want read-only", name, spec.Class, spec.Mutability)
	}
	var raw json.RawMessage
	switch value := args.(type) {
	case json.RawMessage:
		raw = value
	case string:
		raw = json.RawMessage(value)
	case nil:
		raw = json.RawMessage(`{}`)
	default:
		encoded, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("marshal args: %v", err)
		}
		raw = encoded
	}
	return spec.Handler(context.Background(), raw)
}

func lcPayload(t *testing.T, out string) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal payload %q: %v", out, err)
	}
	return payload
}

func lcWantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func lcWantAnyErr(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil, want rejection")
	}
}
