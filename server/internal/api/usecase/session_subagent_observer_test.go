package usecase

import (
	"context"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	types "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

type subagentTestParent struct {
	types.Session
	observer *subagentTestObserver
}
type subagentTestObserver struct {
	syntheticAgentSession
	empty         bool
	model, effort string
}

func (p *subagentTestParent) SubagentObserver(id, model, effort string) types.Session {
	p.observer.id = id
	p.observer.model, p.observer.effort = model, effort
	return p.observer
}
func (o *subagentTestObserver) SubscribeThreadEvents(context.Context) error {
	if !o.empty {
		o.emit(types.Event{Type: types.EventTypeMessageChunk, Data: types.MessageChunk{Content: "child verdict"}})
	}
	return nil
}

func TestCodexSubagentObservesParentConnection(t *testing.T) {
	ctx := context.Background()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	parent, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex", Model: "astra"})
	if err != nil {
		t.Fatal(err)
	}
	s := new(Service)
	observer := &subagentTestObserver{empty: true}
	input := subagentSessionInput{Parent: parent, RootID: "mindfs", Agent: "codex", Model: "astra", Effort: "ultra", FastService: "on", Manager: manager, Pool: &agent.Pool{}, ParentRuntime: &subagentTestParent{observer: observer}, ToolCall: types.ToolCall{CallID: "child", RawType: "subAgentActivity", Status: "running", Meta: map[string]any{"agentThreadId": "child"}}}
	child, err := s.ensureSubagentSession(ctx, input, "child")
	if err != nil {
		t.Fatal(err)
	}
	if child.Model != "" {
		t.Fatalf("guessed parent model %s", child.Model)
	}
	input.ToolCall.Meta["model"] = "terra"
	input.ToolCall.Meta["reasoningEffort"] = "low"
	for _, empty := range []bool{true, false} {
		observer.empty = empty
		done := make(chan string, 1)
		var start string
		input.OnSubAgentAttached = func(c *session.Session, id string) { start = id }
		input.OnSubAgentTurnFinished = func(key, id string) {
			// A new turn can arrive synchronously with the completion notice.
			if _, busy := activeSubagentSubscriptions.Load(input.RootID + ":" + key + ":child"); busy {
				t.Error("finished observer still blocks the next subscription")
			}
			done <- id
		}
		s.ensureSubagentSessions(ctx, input)
		select {
		case id := <-done:
			if start == "" || start != id {
				t.Fatal("missing pending turn")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("observer did not finish")
		}
		got, err := manager.Get(ctx, child.Key, 0)
		if err != nil {
			t.Fatal(err)
		}
		if empty {
			if len(got.Exchanges) != 0 {
				t.Fatal("empty turn persisted")
			}
			continue
		}
		if observer.model != "terra" || observer.effort != "low" || got.Model != "terra" || len(got.Exchanges) != 1 || got.Exchanges[0].Effort != "low" || got.Exchanges[0].FastService == "on" || got.Exchanges[0].Model != "terra" {
			t.Fatalf("incorrect subagent metadata: %+v", got.Exchanges)
		}
	}
}
