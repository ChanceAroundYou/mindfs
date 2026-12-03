package usecase

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// switchReadHintPath 一律返回绝对路径：提示文案不含基准目录，agent 无从判断相对路径
// 该以哪里为准，猜成 home 就读不到文件。worktree 与非 worktree 必须给出同一个路径。
func TestSwitchReadHintPathIsAbsolute(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	basePath := switchReadHintPath(manager, created.Key)
	if !filepath.IsAbs(basePath) {
		t.Fatalf("base path = %q, want absolute path", basePath)
	}
	if !strings.HasSuffix(basePath, filepath.ToSlash(filepath.Join(".mindfs", "sessions", created.Key+".jsonl"))) {
		t.Fatalf("base path = %q, want it to point at this session's exchange log", basePath)
	}
}

func TestRelatedFileRecordPathUsesRuntimeRoot(t *testing.T) {
	rootDir := filepath.Clean("/project/mindfs")
	worktreeRoot := filepath.Join(rootDir, ".worktree", "task-55")

	got := relatedFileRecordPath(rootDir, worktreeRoot, "test.json")
	want := filepath.Join(worktreeRoot, "test.json")
	if got != want {
		t.Fatalf("relatedFileRecordPath relative = %q, want %q", got, want)
	}

	got = relatedFileRecordPath(rootDir, worktreeRoot, ".worktree/task-55/test.json")
	want = filepath.Join(rootDir, ".worktree", "task-55", "test.json")
	if got != want {
		t.Fatalf("relatedFileRecordPath worktree rel = %q, want %q", got, want)
	}
}

func TestBuildUserPromptSelectionOnly(t *testing.T) {
	got := buildUserPrompt("hello", ClientContext{})
	if strings.Contains(got, "[USER_SELECTION]") {
		t.Fatalf("did not expect user selection block without selection: %q", got)
	}

	got = buildUserPrompt("hello", ClientContext{
		Selection: &Selection{
			FilePath: "design/README.md",
		},
	})
	if !strings.Contains(got, "[USER_SELECTION]\nfile: design/README.md") {
		t.Fatalf("expected file-only user selection block, got %q", got)
	}

	got = buildUserPrompt("hello", ClientContext{
		Selection: &Selection{
			FilePath:  "design/README.md",
			StartLine: 1,
			EndLine:   3,
			Text:      "abc",
		},
	})
	if !strings.Contains(got, "[USER_SELECTION]\nfile: design/README.md") {
		t.Fatalf("expected user selection block, got %q", got)
	}
}

func TestBuildPromptAddsReplyTipsOnlyWhenUserMessageFallbackIsRequested(t *testing.T) {
	service := &Service{}

	initial := service.BuildPrompt(BuildPromptInput{
		Message:                       "hello",
		IsInitial:                     true,
		IncludeReplyTipsInUserMessage: true,
	})
	if initial != "hello\n\n"+replyTips {
		t.Fatalf("initial prompt does not put the user message before reply tips: %q", initial)
	}

	followup := service.BuildPrompt(BuildPromptInput{
		Message: "hello again",
	})
	if strings.Contains(followup, "[REPLY_TIPS]") {
		t.Fatalf("follow-up prompt unexpectedly contains reply tips: %q", followup)
	}

	native := service.BuildPrompt(BuildPromptInput{
		Message:   "hello",
		IsInitial: true,
	})
	if native != "hello" {
		t.Fatalf("native-instruction prompt changed the user message: %q", native)
	}

	plugin := service.BuildPrompt(BuildPromptInput{
		Message:   "build a plugin",
		IsInitial: true,
		ClientContext: ClientContext{
			PluginCatalog: "plugin catalog",
		},
	})
	if strings.Contains(plugin, "[REPLY_TIPS]") {
		t.Fatalf("plugin prompt unexpectedly contains reply tips: %q", plugin)
	}
}

func TestSessionNameScore(t *testing.T) {
	testCases := []struct {
		name    string
		message string
		want    int
	}{
		{name: "empty", message: "", want: 0},
		{name: "chinese", message: "请帮我排查会话列表刷新问题", want: 13},
		{name: "english token counts once", message: "abcdefghijkl", want: 1},
		{name: "mixed", message: "修复 session list refresh", want: 5},
		{name: "punctuation ignored", message: "fix, bug!", want: 2},
		{name: "digits join token", message: "fix v2 api", want: 3},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionNameScore(tc.message); got != tc.want {
				t.Fatalf("sessionNameScore(%q) = %d, want %d", tc.message, got, tc.want)
			}
		})
	}
}

func TestNormalizeSessionNameCandidateOnlyCleans(t *testing.T) {
	input := "  \"这是 一个 很长 的 标题 candidate with trailing punctuation!!!\"  "
	want := "这是 一个 很长 的 标题 candidate with trailing punctuation"
	if got := normalizeSessionNameCandidate(input); got != want {
		t.Fatalf("normalizeSessionNameCandidate(%q) = %q, want %q", input, got, want)
	}
}

func TestSessionNameRunnerRealAgent(t *testing.T) {
	if os.Getenv("MINDFS_RUN_REAL_AGENT") != "1" {
		t.Skip("set MINDFS_RUN_REAL_AGENT=1 to run real agent interaction test")
	}

	cfg, err := agent.LoadConfig("")
	if err != nil {
		t.Skipf("LoadConfig failed: %v", err)
	}

	agentName, ok := selectRunnableAgent(cfg)
	if !ok {
		t.Skip("no runnable configured agent found (set MINDFS_IT_AGENT_NAME)")
	}

	pool := agent.NewPool(cfg)
	defer pool.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	got, err := sessionNameRunner(ctx, pool, t.TempDir(), SuggestSessionNameInput{
		SessionKey:   "real-it-" + time.Now().UTC().Format("20060102-150405"),
		Agent:        agentName,
		FirstMessage: "Please help me investigate why the session list does not refresh immediately after a new session is created.",
	})
	if err != nil {
		t.Fatalf("sessionNameRunner returned error: %v", err)
	}
	if strings.TrimSpace(got) == "" {
		t.Fatal("sessionNameRunner returned empty title")
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("sessionNameRunner returned multi-line title: %q", got)
	}
}

func TestSessionNameRunnerSkipsWithoutAgentOrPool(t *testing.T) {
	testCases := []struct {
		name  string
		input SuggestSessionNameInput
	}{
		{
			name: "missing agent",
			input: SuggestSessionNameInput{
				SessionKey:   "s-1",
				FirstMessage: "hello world session title",
			},
		},
		{
			name: "missing pool",
			input: SuggestSessionNameInput{
				SessionKey:   "s-1",
				Agent:        "codex",
				FirstMessage: "hello world session title",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sessionNameRunner(context.Background(), nil, "/tmp/root", tc.input)
			if err != nil || got != "" {
				t.Fatalf("sessionNameRunner = (%q, %v), want empty nil", got, err)
			}
		})
	}
}

// ---- 以下为上游 v0.5.5 独有、与任务组无关的回归测试（合并时保留） ----

func TestAssistantAuxLineBeforeFollowingText(t *testing.T) {
	for _, tc := range []struct {
		before string
		line   int
	}{
		{"", 0},
		{"\n\n", 0},
		{"说明", 1},
		{"说明\n", 1},
		{"说明\n\n", 1},
		{"第一行\n第二行\n", 2},
		{"第一行\n\n第二行\n\n", 3},
	} {
		before := tc.before
		t.Run(fmt.Sprintf("prefix_%q", before), func(t *testing.T) {
			line := currentAssistantLine(before)
			if line != tc.line {
				t.Fatalf("aux line = %d, want %d", line, tc.line)
			}
			// 工具后的文本由 agent 流自带前导换行；累加层不再补分隔空行。
			content := before + "\n\n工具后的回复\n后续内容"
			// Match the history viewer's line-based split around an auxiliary event.
			lines := strings.Split(content, "\n")
			preceding := strings.Join(lines[:line], "\n")
			following := strings.Join(lines[line:], "\n")
			if strings.TrimRight(preceding, "\n") != strings.TrimRight(before, "\n") {
				t.Fatalf("text before tool = %q, want %q", preceding, before)
			}
			if strings.TrimLeft(following, "\n") != "工具后的回复\n后续内容" {
				t.Fatalf("text after tool = %q", following)
			}
		})
	}
}
