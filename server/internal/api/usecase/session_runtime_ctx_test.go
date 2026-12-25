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

func TestBuildRuntimePreambleAddsWorkerNodeRules(t *testing.T) {
	id := agentgw.CallerIdentity{
		NodeName:   "fn",
		RootID:     "local-rag",
		SessionKey: "s1",
		Role:       agentgw.RoleChat,
	}
	got := BuildRuntimePreamble(id, "tok", "/opt/mindfs/skills", "worker")
	for _, want := range []string{"node_role=worker", "control plane lives on the controller", "draft-rN"} {
		if !strings.Contains(got, want) {
			t.Fatalf("preamble missing %q:\n%s", want, got)
		}
	}
}

func TestBuildRuntimePreambleLineLimitAndRoleRules(t *testing.T) {
	chatID := agentgw.CallerIdentity{
		UserID:     "u1",
		NodeName:   "home",
		RootID:     "mindfs",
		SessionKey: "s1",
		Role:       agentgw.RoleChat,
	}
	chat := BuildRuntimePreamble(chatID, "tok-chat", "/opt/mindfs/skills", "")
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
	worker := BuildRuntimePreamble(workerID, "tok-worker", "/opt/mindfs/skills", "")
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

func TestBuildRuntimePreambleIncludesRunflowNodeIDAndWhoami(t *testing.T) {
	id := agentgw.CallerIdentity{
		UserID:        "u1",
		NodeName:      "home",
		RootID:        "mindfs",
		SessionKey:    "s-run",
		TaskID:        "task_42",
		RunflowNodeID: "nr_7",
		Role:          agentgw.RoleWorker,
	}
	got := BuildRuntimePreamble(id, "tok-nr", "/opt/mindfs/skills", "")
	if lines := nonEmptyLines(got); len(lines) > 12 {
		t.Fatalf("preamble has %d lines, want <= 12:\n%s", len(lines), got)
	}
	for _, want := range []string{"node_id=nr_7", "mindfs whoami", "mindfs skill show"} {
		if !strings.Contains(got, want) {
			t.Fatalf("preamble missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "/api/") {
		t.Fatalf("preamble must not embed HTTP routes:\n%s", got)
	}
}

func TestACPReinjectsFreshTokenAfterDaemonRestart(t *testing.T) {
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	current := &session.Session{Key: "acp-long-lived"}

	// Daemon #1: turn 1 issues tok1.
	reg1 := agentgw.NewCallerRegistry()
	s1 := newRuntimeTestService(reg1)
	refreshed1 := !s1.HasLiveRuntimeToken(current.Key, "mindfs", "")
	p1 := s1.BuildPrompt(BuildPromptInput{
		Session:               current,
		Manager:               manager,
		Agent:                 "antigravity",
		Message:               "turn 1",
		IsInitial:             true,
		RuntimeInUserPrompt:   true,
		RuntimeTokenRefreshed: refreshed1,
	})
	tok1 := tokenAfterCallerFlag(t, p1)
	if _, ok := reg1.Resolve(tok1); !ok {
		t.Fatalf("tok1 not registered on daemon #1")
	}

	// Daemon #1: turn 2 (continuation, live token) must NOT repeat preamble.
	refreshed2 := !s1.HasLiveRuntimeToken(current.Key, "mindfs", "")
	if refreshed2 {
		t.Fatalf("expected live token on turn 2")
	}
	p2 := s1.BuildPrompt(BuildPromptInput{
		Session:               current,
		Manager:               manager,
		Agent:                 "antigravity",
		Message:               "turn 2",
		IsInitial:             false,
		RuntimeInUserPrompt:   true,
		RuntimeTokenRefreshed: refreshed2,
	})
	if strings.Contains(p2, "[MINDFS_RUNTIME]") {
		t.Fatalf("turn 2 with live token unexpectedly repeated preamble:\n%s", p2)
	}

	// Daemon #2 restarts with fresh empty CallerRegistry: tok1 is stale, and
	// non-initial resumed ACP turn MUST re-inject a fresh valid token.
	reg2 := agentgw.NewCallerRegistry()
	s2 := newRuntimeTestService(reg2)
	if _, ok := reg2.Resolve(tok1); ok {
		t.Fatalf("stale tok1 unexpectedly valid after daemon restart")
	}
	refreshed3 := !s2.HasLiveRuntimeToken(current.Key, "mindfs", "")
	if !refreshed3 {
		t.Fatalf("expected HasLiveRuntimeToken=false after daemon restart")
	}
	p3 := s2.BuildPrompt(BuildPromptInput{
		Session:               current,
		Manager:               manager,
		Agent:                 "antigravity",
		Message:               "turn 3 after restart",
		IsInitial:             false,
		RuntimeInUserPrompt:   true,
		RuntimeTokenRefreshed: refreshed3,
	})
	if !strings.Contains(p3, "[MINDFS_RUNTIME]") {
		t.Fatalf("post-restart resumed ACP turn missing [MINDFS_RUNTIME]:\n%s", p3)
	}
	tok2 := tokenAfterCallerFlag(t, p3)
	if tok2 == tok1 {
		t.Fatalf("re-issued token matched stale tok1")
	}
	if id, ok := reg2.Resolve(tok2); !ok || id.SessionKey != current.Key || id.Role != agentgw.RoleChat {
		t.Fatalf("fresh tok2 resolve = %+v ok=%v", id, ok)
	}
}

func TestRuntimeCallerIdentityPopulatesAgentAndReplacesOnSwitch(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	s := newRuntimeTestService(reg)
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	current := &session.Session{Key: "sess-switch"}

	// First turn on codex stamps Agent="codex" into CallerIdentity.
	instr := s.UserAgentDeveloperInstructions(current.Key, "mindfs", "", "codex")
	codexTok := tokenAfterCallerFlag(t, instr)
	id1, ok := reg.Resolve(codexTok)
	if !ok || id1.Agent != "codex" {
		t.Fatalf("codex identity = %+v ok=%v, want Agent=codex", id1, ok)
	}

	// Switching the session to ACP (antigravity) must replace the stale codex
	// token deterministically and stamp Agent="antigravity" into the new token.
	reg.SetSessionInboundHop(current.Key, 2)
	prompt := s.BuildPrompt(BuildPromptInput{
		Session:               current,
		Manager:               manager,
		Agent:                 "antigravity",
		Message:               "switch turn",
		RuntimeInUserPrompt:   true,
		RuntimeTokenRefreshed: !s.HasLiveRuntimeToken(current.Key, "mindfs", "", "antigravity"),
	})
	acpTok := tokenAfterCallerFlag(t, prompt)
	if acpTok == codexTok {
		t.Fatalf("agent switch reused stale codex token")
	}
	if _, ok := reg.Resolve(codexTok); ok {
		t.Fatalf("stale codex token still resolves after agent switch")
	}
	id2, ok := reg.Resolve(acpTok)
	if !ok || id2.Agent != "antigravity" {
		t.Fatalf("acp identity = %+v ok=%v, want Agent=antigravity", id2, ok)
	}
	if hop := reg.SessionInboundHop(current.Key); hop != 2 {
		t.Fatalf("inbound hop = %d, want 2 preserved", hop)
	}
	if !s.HasLiveRuntimeToken(current.Key, "mindfs", "", "antigravity") {
		t.Fatalf("HasLiveRuntimeToken should be true for antigravity after switch")
	}
}

func TestEnsureAgentSessionSkipsPremintForPromptInjectedACP(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	s := newRuntimeTestService(reg)
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	current := &session.Session{Key: "acp-retry"}

	// ACP does not support DeveloperInstructions (supportsDevInstr == false),
	// so ensureAgentSession must NOT pre-mint a caller token before BuildPrompt
	// runs; otherwise a failed open would suppress post-restart re-injection.
	if tok := s.openSessionCallerToken(current, manager, "antigravity", false); tok != "" {
		t.Fatalf("openSessionCallerToken(supportsDevInstr=false) = %q, want empty", tok)
	}
	if s.HasLiveRuntimeToken(current.Key, "mindfs", "", "antigravity") {
		t.Fatalf("ACP open must not pre-populate registry before BuildPrompt")
	}
	// Claude/Codex (supportsDevInstr == true) still receives a token with Agent set.
	claudeTok := s.openSessionCallerToken(current, manager, "claude", true)
	if id, ok := reg.Resolve(claudeTok); !ok || id.Agent != "claude" {
		t.Fatalf("openSessionCallerToken(claude) resolved = %+v ok=%v, want Agent=claude", id, ok)
	}
}

func TestSDKResumeRestoresCallerOnce(t *testing.T) {
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	current := &session.Session{Key: "resumed"}
	for _, name := range []string{"codex", "claude"} {
		t.Run(name, func(t *testing.T) {
			reg := agentgw.NewCallerRegistry()
			svc := newRuntimeTestService(reg)
			if svc.needsRuntimeTokenRefresh(current, manager, true, true, name) {
				t.Fatal("fresh SDK thread already receives developer instructions")
			}
			refresh := svc.needsRuntimeTokenRefresh(current, manager, true, false, name)
			dev := svc.UserAgentDeveloperInstructions(current.Key, manager.Root().ID, current.TaskID, name)
			lines := 5
			prompt := svc.BuildPrompt(BuildPromptInput{Session: current, Manager: manager, Agent: name, Message: "resume", LinesBeforeThisTurn: &lines, RuntimeInUserPrompt: refresh, RuntimeTokenRefreshed: refresh})
			token := tokenAfterCallerFlag(t, prompt)
			id, ok := reg.Resolve(token)
			if !ok || token != tokenAfterCallerFlag(t, dev) || id.Agent != name || id.SessionKey != current.Key || id.Role != agentgw.RoleChat {
				t.Fatal("SDK resume did not restore the server-issued caller")
			}
			svc.runtimePromptReceipt(current, manager, name)(true)
			if svc.needsRuntimeTokenRefresh(current, manager, true, false, name) {
				t.Fatal("live SDK caller refreshed twice")
			}
		})
	}
}
