package session

import (
	"testing"

	rootfs "mindfs/server/internal/fs"
)

func TestListAgentSwitchBeforeReply(t *testing.T) {
	ctx := t.Context()
	root := rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir())
	m := NewManager(root)
	s, err := m.Create(ctx, CreateInput{Type: TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "codex", "claude"} {
		if err := m.AddExchangeForAgent(ctx, s, "user", "prompt", agent, "", "", ""); err != nil {
			t.Fatal(err)
		}
		reader := NewManager(root)
		list, err := reader.List(ctx, ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		pinned, err := reader.ListByKeys(ctx, []string{s.Key})
		if err != nil {
			t.Fatal(err)
		}
		for _, items := range [][]*Session{list, pinned} {
			if len(items) != 1 || len(items[0].Exchanges) != 0 || InferAgentFromSession(items[0]) != agent {
				t.Fatalf("want %s before reply, got %+v", agent, items)
			}
		}
	}
}
