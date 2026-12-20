package usecase

import (
	"context"
	"strings"
	"testing"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// senderTestRegistry wraps a real *fs.Registry but exposes no agent pool, so
// SendMessage persists the user turn and then returns early at the nil-pool
// guard. That is exactly the seam we need: the persisted user exchange is the
// only observable side effect, and the turn never touches a live runtime.
type senderTestRegistry struct {
	Registry
	rootID  string
	manager *session.Manager
}

func (r *senderTestRegistry) GetRoot(rootID string) (fs.RootInfo, error) {
	return r.manager.Root(), nil
}

func (r *senderTestRegistry) GetSessionManager(rootID string) (*session.Manager, error) {
	return r.manager, nil
}

// GetProber / GetAgentPool return nil so applyMessageRuntimeDefaults is a no-op
// and SendMessage returns at the nil-pool guard right after persisting the user
// exchange — exactly the seam under test.
func (r *senderTestRegistry) GetProber() *agent.Prober  { return nil }
func (r *senderTestRegistry) GetAgentPool() *agent.Pool { return nil }

func TestSessionMessagePersistsSenderAndPrefixesPrompt(t *testing.T) {
	ctx := context.Background()
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "SenderTarget"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	service := &Service{Registry: &senderTestRegistry{rootID: "mindfs", manager: manager}}

	sender := &session.ExchangeSender{
		FromNode:       "home",
		FromRootID:     "mindfs",
		FromSessionKey: "sess-1",
		FromAgent:      "antigravity",
		FromRole:       "chat",
		HopDepth:       1,
		ReplyMode:      "async",
	}
	if err := service.SendMessage(ctx, SendMessageInput{
		RootID:  "mindfs",
		Key:     created.Key,
		Agent:   "claude",
		Content: "cross-node hello",
		Sender:  sender,
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	persisted, err := manager.Get(ctx, created.Key, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	var user *session.Exchange
	for i := range persisted.Exchanges {
		if persisted.Exchanges[i].Role == "user" {
			user = &persisted.Exchanges[i]
		}
	}
	if user == nil {
		t.Fatalf("no user exchange persisted: %+v", persisted.Exchanges)
	}
	if user.Sender == nil {
		t.Fatalf("user exchange is missing Sender: %+v", user)
	}
	got := *user.Sender
	if got.FromNode != "home" || got.FromSessionKey != "sess-1" || got.FromAgent != "antigravity" ||
		got.FromRole != "chat" || got.HopDepth != 1 || got.ReplyMode != "async" {
		t.Fatalf("persisted Sender = %+v, want the full inbound envelope", got)
	}

	// The prompt handed to the target agent is prefixed with the source envelope.
	prompt := service.BuildPrompt(BuildPromptInput{
		Message: "cross-node hello",
		Sender:  sender,
	})
	prefix := "[AGENT_MESSAGE from=home/sess-1 (agent=antigravity, role=chat)]"
	if !strings.HasPrefix(prompt, prefix+"\n\n") {
		t.Fatalf("prompt does not start with sender prefix %q: %q", prefix, prompt)
	}
}

func TestFormatAgentMessagePrefix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sender *session.ExchangeSender
		want   string
	}{
		{"nil", nil, ""},
		{
			"standard",
			&session.ExchangeSender{FromNode: "home", FromSessionKey: "sess-1", FromAgent: "antigravity", FromRole: "chat"},
			"[AGENT_MESSAGE from=home/sess-1 (agent=antigravity, role=chat)]",
		},
		{
			"node only",
			&session.ExchangeSender{FromNode: "home", FromAgent: "claude", FromRole: "worker"},
			"[AGENT_MESSAGE from=home (agent=claude, role=worker)]",
		},
		{
			"both empty falls back to unknown",
			&session.ExchangeSender{},
			"[AGENT_MESSAGE from=unknown]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatAgentMessagePrefix(tc.sender); got != tc.want {
				t.Fatalf("FormatAgentMessagePrefix = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSendMessageFiresOnCompleteOnEarlyError(t *testing.T) {
	manager := session.NewManager(fs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	service := &Service{Registry: &senderTestRegistry{rootID: "mindfs", manager: manager}}

	called := false
	var got MessageComplete
	err := service.SendMessage(context.Background(), SendMessageInput{
		RootID:  "mindfs",
		Key:     "missing-session-key",
		Agent:   "claude",
		Content: "hello",
		OnComplete: func(c MessageComplete) {
			called = true
			got = c
		},
	})
	if err == nil {
		t.Fatal("expected error for missing session key")
	}
	if !called || got.Err == nil {
		t.Fatalf("OnComplete called=%v err=%v, want called with error so WaitTurn never hangs", called, got.Err)
	}
}
