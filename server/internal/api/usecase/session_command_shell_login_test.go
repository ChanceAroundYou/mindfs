package usecase

import (
	"testing"

	"mindfs/server/internal/session"
)

// CUSTOM(G-TY): Antigravity 登录是 agent 级操作，不依赖会话当前对话 agent。
// 在 claude 会话里点 Antigravity 登录不能被 "agent does not match session agent"
// 挡住；Codex 登录与普通 slash command 仍保持原有的会话 agent 门禁。
func TestAllowsTransientSlashCommandOnSession(t *testing.T) {
	t.Parallel()

	claudeSession := &session.Session{Exchanges: []session.Exchange{{Agent: "claude"}}}
	cases := []struct {
		name      string
		session   *session.Session
		command   string
		agentName string
		want      bool
	}{
		{"antigravity login in claude session", claudeSession, "login", "antigravity", true},
		{"antigravity login in empty session", &session.Session{}, "login", "antigravity", true},
		{"codex login in claude session", claudeSession, "login", "codex", false},
		{"codex status in claude session", claudeSession, "status", "codex", false},
		{"claude command in claude session", claudeSession, "status", "claude", true},
		{"codex status in empty session", &session.Session{}, "status", "codex", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := allowsTransientSlashCommandOnSession(tc.session, tc.command, tc.agentName); got != tc.want {
				t.Fatalf("allowsTransientSlashCommandOnSession() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsStandaloneAgentLogin(t *testing.T) {
	t.Parallel()

	if !isStandaloneAgentLogin("login", "Antigravity") {
		t.Fatal("antigravity login must be standalone")
	}
	if isStandaloneAgentLogin("login", "codex") {
		t.Fatal("codex login is not standalone")
	}
	if isStandaloneAgentLogin("status", "antigravity") {
		t.Fatal("only login is standalone")
	}
}
