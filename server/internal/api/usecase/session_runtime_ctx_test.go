package usecase

import (
	"strings"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// runtimeTestRegistry embeds the real Registry interface so every unrelated
// method is satisfied at compile time; only the runtime-context seam is used.
type runtimeTestRegistry struct {
	Registry
	cfg    RuntimeContextConfig
	userID string
}

func (r *runtimeTestRegistry) RuntimeContext() RuntimeContextConfig { return r.cfg }
func (r *runtimeTestRegistry) RuntimeUserID() string                { return r.userID }

func newRuntimeTestService(reg *agentgw.CallerRegistry) *Service {
	return &Service{Registry: &runtimeTestRegistry{
		cfg: RuntimeContextConfig{
			NodeName:  "home",
			SkillsDir: "/opt/mindfs/skills",
			Registry:  reg,
		},
		userID: "u1",
	}}
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func tokenAfterCallerFlag(t *testing.T, s string) string {
	t.Helper()
	const marker = "--caller-token "
	idx := strings.Index(s, marker)
	if idx < 0 {
		t.Fatalf("preamble has no %q: %q", strings.TrimSpace(marker), s)
	}
	fields := strings.Fields(s[idx+len(marker):])
	if len(fields) == 0 {
		t.Fatalf("preamble has no token after %q: %q", strings.TrimSpace(marker), s)
	}
	return strings.TrimRight(fields[0], ".,;:`")
}

func TestBuildRuntimePreambleLineLimitAndRoleRules(t *testing.T) {
	chatID := agentgw.CallerIdentity{
		UserID:     "u1",
		NodeName:   "home",
		RootID:     "mindfs",
		SessionKey: "s1",
		Role:       agentgw.RoleChat,
	}
	chat := BuildRuntimePreamble(chatID, "tok-chat", "/opt/mindfs/skills")
	if lines := nonEmptyLines(chat); len(lines) > 12 {
		t.Fatalf("preamble has %d non-empty lines, want <= 12:\n%s", len(lines), chat)
	}
	for _, want := range []string{
		"[MINDFS_RUNTIME]",
		"node=home",
		"role=chat",
		"root_id=mindfs",
		"session_key=s1",
		"--caller-token",
		"tok-chat",
		"mindfs skill list",
	} {
		if !strings.Contains(chat, want) {
			t.Fatalf("preamble missing %q:\n%s", want, chat)
		}
	}
	if strings.Contains(chat, "/api/") {
		t.Fatalf("preamble must not embed HTTP routes:\n%s", chat)
	}

	workerID := chatID
	workerID.TaskID = "task_1"
	workerID.Role = agentgw.RoleWorker
	worker := BuildRuntimePreamble(workerID, "tok-worker", "/opt/mindfs/skills")
	if !strings.Contains(worker, "Worker rule:") {
		t.Fatalf("worker preamble missing worker rule:\n%s", worker)
	}
	if strings.Contains(worker, "Chat rule:") {
		t.Fatalf("worker preamble must not carry the chat rule:\n%s", worker)
	}
	if !strings.Contains(chat, "Chat rule:") {
		t.Fatalf("chat preamble missing chat rule:\n%s", chat)
	}
	if strings.Contains(chat, "Worker rule:") {
		t.Fatalf("chat preamble must not carry the worker rule:\n%s", chat)
	}
}

func TestClaudeAndCodexInjectRuntimeContextOnResume(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	s := newRuntimeTestService(reg)

	// The helper is used on every Claude/Codex open, initial or resume.
	got := s.UserAgentDeveloperInstructions("s1", "mindfs", "")
	if !strings.Contains(got, replyTips) {
		t.Fatalf("developer instructions lost the reply tips block:\n%s", got)
	}
	if !strings.Contains(got, "[MINDFS_RUNTIME]") {
		t.Fatalf("developer instructions missing runtime preamble:\n%s", got)
	}
	token := tokenAfterCallerFlag(t, got)
	id, ok := reg.Resolve(token)
	if !ok {
		t.Fatalf("token %q from developer instructions is not registered", token)
	}
	if id.SessionKey != "s1" || id.RootID != "mindfs" || id.Role != agentgw.RoleChat {
		t.Fatalf("issued identity = %+v, want chat identity for s1/mindfs", id)
	}

	// A second turn while the token is live must reuse it, not mint a new one.
	again := s.UserAgentDeveloperInstructions("s1", "mindfs", "")
	if gotToken := tokenAfterCallerFlag(t, again); gotToken != token {
		t.Fatalf("resume issued a new token %q, want reuse of %q", gotToken, token)
	}

	worker := s.UserAgentDeveloperInstructions("s2", "mindfs", "task_9")
	workerToken := tokenAfterCallerFlag(t, worker)
	workerID, ok := reg.Resolve(workerToken)
	if !ok || workerID.TaskID != "task_9" || workerID.Role != agentgw.RoleWorker {
		t.Fatalf("worker identity = %+v ok=%v, want task_9 worker", workerID, ok)
	}
}

func TestACPInjectsRuntimeContextOnInitialSwitchAndPostCompact(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	s := newRuntimeTestService(reg)
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	current := &session.Session{Key: "s1"}

	cases := []struct {
		name string
		in   BuildPromptInput
	}{
		{
			name: "initial",
			in: BuildPromptInput{
				Session:             current,
				Manager:             manager,
				Agent:               "acp",
				Message:             "hello",
				IsInitial:           true,
				RuntimeInUserPrompt: true,
			},
		},
		{
			name: "agent switch",
			in: func() BuildPromptInput {
				before, last := 3, 0
				return BuildPromptInput{
					Session:             current,
					Manager:             manager,
					Agent:               "acp",
					Message:             "hello",
					LinesBeforeThisTurn: &before,
					AgentCtxSeq:         &last,
					RuntimeInUserPrompt: true,
				}
			}(),
		},
		{
			name: "post compact",
			in: BuildPromptInput{
				Session:             current,
				Manager:             manager,
				Agent:               "acp",
				Message:             "hello",
				JustCompacted:       true,
				RuntimeInUserPrompt: true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := s.BuildPrompt(tc.in)
			if !strings.Contains(got, "[MINDFS_RUNTIME]") {
				t.Fatalf("prompt missing runtime preamble:\n%s", got)
			}
			if !strings.Contains(got, "root_id=mindfs") || !strings.Contains(got, "session_key=s1") {
				t.Fatalf("prompt missing runtime identity:\n%s", got)
			}
			if token := tokenAfterCallerFlag(t, got); token == "" {
				t.Fatalf("prompt missing caller token:\n%s", got)
			}
		})
	}
}

func TestRouterSessionDoesNotReceiveUserRuntimePreamble(t *testing.T) {
	s := newRuntimeTestService(agentgw.NewCallerRegistry())
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	current := &session.Session{Key: "router-1", Type: session.TypeRouter}

	got := s.BuildPrompt(BuildPromptInput{
		Session:             current,
		Manager:             manager,
		Agent:               "claude",
		Message:             "route this",
		IsInitial:           true,
		RuntimeInUserPrompt: true,
	})
	if strings.Contains(got, "[MINDFS_RUNTIME]") {
		t.Fatalf("router session must not receive the user runtime preamble:\n%s", got)
	}
}
