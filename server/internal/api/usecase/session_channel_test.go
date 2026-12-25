package usecase

import (
	"strings"
	"testing"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestSessionChannelPromptAndFallback(t *testing.T) {
	registry := agentgw.NewCallerRegistry()
	channels := agentgw.NewSessionChannels("local-test")
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK}, {Name: "dsh", Protocol: agent.ProtocolACP}}})
	defer pool.CloseAll()
	svc := &Service{Registry: &sdkDeliveryRegistry{routerStepsRegistry: &routerStepsRegistry{pool: pool}, runtime: RuntimeContextConfig{Registry: registry, Channels: channels}}}
	m := session.NewManager(fs.NewRootInfo("r", "r", t.TempDir()))
	for _, tc := range []struct {
		name, task string
		managed    bool
	}{{"dsh", "", false}, {"codex", "task", false}, {"codex", "", true}} {
		cur := &session.Session{Key: "s", Type: session.TypeChat, TaskID: tc.task}
		for _, model := range []string{"before", "after"} {
			cur.Model = model
			prompt := svc.UserAgentDeveloperInstructions(cur.Key, "r", tc.task, tc.name)
			if strings.Contains(prompt, "--caller-token") == tc.managed {
				t.Fatalf("incorrect prompt for %s task %q", tc.name, tc.task)
			}
			if tc.managed {
				if _, _, ok := registry.TokenForSession(cur.Key); ok {
					t.Fatal("stale token still live")
				}
				if svc.needsRuntimeTokenRefresh(cur, m, true, false, tc.name) {
					t.Fatal("channel depends on token refresh")
				}
				if svc.openSessionCallerToken(cur, m, tc.name, true) != "" {
					t.Fatal("credential injected into environment")
				}
			}
		}
	}
}

func TestSessionChannelExcludesHiddenAndTaskSessions(t *testing.T) {
	registry := agentgw.NewCallerRegistry()
	channels := agentgw.NewSessionChannels("local-test")
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK}}})
	defer pool.CloseAll()
	svc := &Service{Registry: &sdkDeliveryRegistry{routerStepsRegistry: &routerStepsRegistry{pool: pool}, runtime: RuntimeContextConfig{Registry: registry, Channels: channels}}}
	for _, cur := range []*session.Session{{Key: "dispatch", Type: session.TypeDispatch}, {Key: "worker", Type: session.TypeChat, TaskID: "task"}, {Key: "child", Type: session.TypeChat, ParentSessionKey: "parent"}} {
		scoped := svc.forRuntimeSession(cur)
		if scoped.sessionChannel(cur.TaskID, "codex") != "" {
			t.Fatal("non-chat acquired a managed channel")
		}
		if !strings.Contains(scoped.UserAgentDeveloperInstructions(cur.Key, "r", cur.TaskID, "codex"), "--caller-token") {
			t.Fatal("missing legacy binding")
		}
	}
	if svc.sessionChannel("", "codex") == "" {
		t.Fatal("modified shared service")
	}
}
