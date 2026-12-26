package codex

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

type observerTestExec struct {
	args   chan sdk.CodexExecArgs
	lines  chan sdk.ExecResult
	closed atomic.Bool
}

func (e *observerTestExec) Run(sdk.CodexExecArgs) <-chan sdk.ExecResult {
	c := make(chan sdk.ExecResult)
	close(c)
	return c
}
func (e *observerTestExec) SubscribeThreadEvents(args sdk.CodexExecArgs) <-chan sdk.ExecResult {
	e.args <- args
	return e.lines
}
func (e *observerTestExec) Close() error { e.closed.Store(true); return nil }

func TestSubagentObserverUsesParentConnectionAndChildModel(t *testing.T) {
	exec := &observerTestExec{args: make(chan sdk.CodexExecArgs, 1), lines: make(chan sdk.ExecResult, 3)}
	client := sdk.NewCodexWithExec(exec, sdk.CodexOptions{})
	parent := &session{client: client, thread: client.ResumeThread("parent", sdk.ThreadOptions{}), threadID: "parent", threadOpts: sdk.ThreadOptions{Model: "parent-model"}, dedicated: true}
	parentEvents := make(chan types.Event, 1)
	parent.OnUpdate(func(ev types.Event) { parentEvents <- ev })
	child := parent.SubagentObserver("child", "gpt-6.1-terra", "high")
	if child == nil || child.SessionID() != "child" || child.CurrentModel() != "gpt-6.1-terra" {
		t.Fatalf("wrong child identity/model: %#v", child)
	}
	if err := child.SendMessage(context.Background(), "text"); !errors.Is(err, errObserverReadOnly) {
		t.Fatalf("observer unexpectedly sends turns: %v", err)
	}
	if err := child.SetModel(context.Background(), "wrong"); !errors.Is(err, errObserverReadOnly) {
		t.Fatalf("observer unexpectedly changes model: %v", err)
	}
	stream := child.(types.ThreadEventSubscriber)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- stream.SubscribeThreadEvents(ctx) }()
	var args sdk.CodexExecArgs
	select {
	case args = <-exec.args:
	case <-time.After(time.Second):
		t.Fatal("observer did not subscribe")
	}
	if args.ThreadId == nil || *args.ThreadId != "child" || args.Model != "" || args.ModelReasoningEffort != "" || args.AskUserHandler != nil || args.ApprovalHandler != nil {
		t.Fatalf("subscription inherited parent settings: %+v", args)
	}
	childEvents := make(chan types.Event, 1)
	child.OnUpdate(func(ev types.Event) { childEvents <- ev })
	exec.lines <- sdk.ExecResult{Line: `{"type":"item.updated","item":{"id":"one","type":"agent_message","text":"child output"}}`}
	select {
	case ev := <-childEvents:
		if text, ok := ev.Data.(types.MessageChunk); !ok || !strings.Contains(text.Content, "child output") {
			t.Fatalf("unexpected child event: %#v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("child did not get event")
	}
	select {
	case ev := <-parentEvents:
		t.Fatalf("child event leaked to parent: %#v", ev)
	default:
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("observer cancellation blocked")
	}
	if args.Context.Err() != nil {
		t.Fatal("observer cancellation reached SDK context and could interrupt the child")
	}
	close(exec.lines)
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	if exec.closed.Load() {
		t.Fatal("observer closed shared parent client")
	}
	if parent.SessionID() != "parent" || parent.CurrentModel() != "parent-model" {
		t.Fatal("observer changed parent identity or model")
	}
}

func TestSubagentObserverRequiresIdentity(t *testing.T) {
	if (&session{}).SubagentObserver("child", "model", "high") != nil {
		t.Fatal("nil client accepted")
	}
}
