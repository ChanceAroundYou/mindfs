package usecase

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// Reproduce a resumed SDK thread. Opening the SDK builds instructions even
// when the native thread keeps its old instructions.
func TestRuntimeResumeAfterCompact(t *testing.T) {
	for _, cmd := range []string{"/compact", "/compact preserve conclusions", "/compact\nextra"} {
		t.Run(cmd, func(t *testing.T) {
			manager := session.NewManager(fs.NewRootInfo("project", "project", t.TempDir()))
			current := &session.Session{Key: "original", Model: "model-a"}
			svc := newRuntimeTestService(agentgw.NewCallerRegistry())
			refresh := svc.needsRuntimeTokenRefresh(current, manager, true, false, "codex")
			svc.UserAgentDeveloperInstructions(current.Key, manager.Root().ID, "", "codex")
			prompt := svc.BuildPrompt(BuildPromptInput{Session: current, Manager: manager, Agent: "codex", Message: cmd, RuntimeInUserPrompt: refresh, RuntimeTokenRefreshed: refresh})
			if strings.Contains(prompt, "[MINDFS_RUNTIME]") {
				t.Error("control command carries a runtime block")
			}
			current.Model = "model-b"
			if !svc.needsRuntimeTokenRefresh(current, manager, true, false, "codex") {
				t.Error("SDK open consumed the first ordinary turn's refresh")
			}
		})
	}
}

func TestRuntimePromptDeliveryAcrossResume(t *testing.T) {
	for _, tc := range []struct {
		name        string
		compact     bool
		switchModel bool
	}{
		{"direct", false, false},
		{"compact", true, false},
		{"switch", false, true},
		{"compact-switch", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := session.NewManager(fs.NewRootInfo("project", "project", t.TempDir()))
			current := &session.Session{Key: "original", Model: "model-a", TaskID: "task-original"}
			previous := newRuntimeTestService(agentgw.NewCallerRegistry())
			old := tokenAfterCallerFlag(t, previous.UserAgentDeveloperInstructions(current.Key, manager.Root().ID, current.TaskID, "codex"))
			registry := agentgw.NewCallerRegistry()
			svc := newRuntimeTestService(registry)
			lines := 4
			turn := func(message string, wantPrompt bool, success bool) {
				t.Helper()
				refresh := svc.needsRuntimeTokenRefresh(current, manager, true, false, "codex")
				dev := svc.UserAgentDeveloperInstructions(current.Key, manager.Root().ID, current.TaskID, "codex")
				prompt := svc.BuildPrompt(BuildPromptInput{Session: current, Manager: manager, Agent: "codex", Message: message, RuntimeInUserPrompt: refresh, RuntimeTokenRefreshed: refresh, LinesBeforeThisTurn: &lines, AgentCtxSeq: &lines})
				want := 0
				if wantPrompt {
					want = 1
				}
				if got := strings.Count(prompt, "[MINDFS_RUNTIME]"); got != want {
					t.Fatalf("message=%q runtime blocks=%d wantPrompt=%v", message, got, wantPrompt)
				}
				if wantPrompt {
					token := tokenAfterCallerFlag(t, prompt)
					id, ok := registry.Resolve(token)
					if !ok || token == old || token != tokenAfterCallerFlag(t, dev) || id.TaskID != current.TaskID || id.SessionKey != current.Key || id.Role != agentgw.RoleWorker || id.RootID != manager.Root().ID {
						t.Fatal("runtime caller scope changed")
					}
				}
				svc.runtimePromptReceipt(current, manager, "codex")(success && !runtimeCompactCommand(message))
			}
			if tc.compact {
				turn("/compact", false, true)
			}
			if tc.switchModel {
				current.Model = "model-b"
			}
			turn("resume", true, true)
			turn("next", false, true)
			current.Model = "model-c"
			turn("after switch", true, false)
			turn("retry", true, true)
			turn("/compact", false, true)
			turn("after second compact", true, true)
			turn("next", false, true)
			if _, ok := registry.Resolve(old); ok {
				t.Fatal("old token became valid after restart")
			}
			late := svc.runtimePromptReceipt(current, manager, "codex")
			registry.RevokeSession(current.Key)
			late(true)
			if _, _, live := registry.TokenForSession(current.Key); live {
				t.Fatal("late callback restored revoked credential")
			}
		})
	}
}

type sdkDeliveryRegistry struct {
	*routerStepsRegistry
	runtime RuntimeContextConfig
}

func (r *sdkDeliveryRegistry) RuntimeUserID() string                { return "local-test" }
func (r *sdkDeliveryRegistry) RuntimeContext() RuntimeContextConfig { return r.runtime }

// Drive the shared SDK send path through a fake subprocess. Capture only the
// presence of a block so no credential ends up in the test report.
func TestRuntimePromptDeliverySendMessage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	root, err := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json")).Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manager := session.NewManager(root)
	cur, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Restore", Agent: "claude-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := persistUserTurnExchange(ctx, manager, cur, "history", "claude-test", "", "", "", time.Now().Add(-time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "stub")
	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      request_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$request_id"
      ;;
    *'"type":"user"'*)
      case "$line" in
       *MINDFS_RUNTIME*) echo runtime ;;
       *) echo plain ;;
      esac >> "$0.seen"
      printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"sdk-session"}'
      ;;
  esac
done
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude-test", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	defer pool.CloseAll()
	r := &sdkDeliveryRegistry{routerStepsRegistry: &routerStepsRegistry{root: root, manager: manager, pool: pool}, runtime: RuntimeContextConfig{Registry: agentgw.NewCallerRegistry(), NodeName: "test"}}
	svc := &Service{Registry: r}
	for _, input := range []struct{ message, model string }{{"/compact", "model-a"}, {"resume", "model-a"}, {"next", "model-a"}, {"switched", "model-b"}, {"next B", "model-b"}} {
		if err := svc.SendMessage(ctx, SendMessageInput{RootID: root.ID, Key: cur.Key, Agent: "claude-test", Content: input.message, Model: input.model}); err != nil {
			t.Fatal(err)
		}
	}
	seen, err := os.ReadFile(cli + ".seen")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(string(seen)), ","); got != "plain,runtime,plain,runtime,plain" {
		t.Fatalf("runtime blocks by turn: %s", got)
	}
}
