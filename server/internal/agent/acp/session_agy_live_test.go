package acp

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

// Run only via testdata/agy/run.sh. Never use an existing account or provider.
func TestAGYLoopbackChat(t *testing.T) {
	mode := os.Getenv("MINDFS_AGY_LOOPBACK_CASE")
	if mode == "" {
		t.Skip("requires loopback-only namespace")
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) != 1 || ifs[0].Name != "lo" || !strings.HasPrefix(os.Getenv("AGY_LLM_GATEWAY_URL"), "http://127.0.0.1:") {
		t.Fatal("not isolated")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 17*time.Second)
	defer cancel()
	pr, err := Start(ctx, "antigravity", os.Getenv("AGY"), []string{"acp", "--disable-telemetry", "--include-default-customizations=false"}, os.Getenv("HOME"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	if err = pr.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if err = pr.NewSession(ctx, "probe", os.Getenv("HOME")); err != nil {
		t.Fatal(err)
	}
	s := &session{proc: pr, sessionKey: "probe", agentName: "antigravity"}
	var signal sync.Once
	ready := make(chan struct{})
	var text strings.Builder
	var ends int
	var timerDone, commandDone bool
	timer := mode == "timer" || mode == "any" || mode == "never"
	s.OnUpdate(func(ev types.Event) {
		mark := false
		switch m := ev.Data.(type) {
		case types.MessageChunk:
			text.WriteString(m.Content)
			mark = mode == "text" && strings.Contains(text.String(), "PARTIAL")
		case types.ToolCall:
			if mode == "child" {
				mark = m.Meta["agy_subagent_dispatch"] == true && m.Status == "complete"
			}
			if m.CallID == "call_1" {
				if (timer || mode == "cancel") && m.Status == "running" {
					mark = true
				}
				timerDone = timerDone || m.Status == "complete"
			}
			if mode == "mixed" && m.CallID == "call_2" {
				mark = m.Status == "running"
				commandDone = commandDone || m.Status == "complete"
			}
		}
		if ev.Type == types.EventTypeMessageDone {
			ends++
		}
		if mark {
			signal.Do(func() { close(ready) })
		}
	})
	result := make(chan error, 1)
	go func() { result <- s.SendMessage(types.WithPromptTurnID(ctx, "turn-a"), "USER_A") }()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("early return: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	time.Sleep(300 * time.Millisecond)
	receipts := make(chan types.SteerReceipt, 2)
	for _, body := range []string{"USER_B", "USER_C"} {
		id, send := s.ChatSteerTarget()
		if id != "turn-a" {
			t.Fatal("target unavailable", id)
		}
		submitted := make(chan struct{})
		go func() { r, _ := send(types.WithSteerSubmitted(ctx, func() { close(submitted) }), body); receipts <- r }()
		select {
		case <-submitted:
		case <-ctx.Done():
			t.Fatal("no submission", body)
		}
		time.Sleep(300 * time.Millisecond)
	}
	if mode == "cancel" {
		if err := s.CancelCurrentTurn(); err != nil {
			t.Fatal(err)
		}
	}
	err = <-result
	if mode == "cancel" {
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cancellation lost", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r := <-receipts; r != types.SteerReceiptSent {
			t.Fatal("bad receipt", r)
		}
	}
	if ends != 1 || text.Len() == 0 {
		t.Fatalf("ends=%d output=%q", ends, text.String())
	}
	if mode == "text" && !strings.Contains(text.String(), "PARTIALTAIL") {
		t.Fatal("lost tail", text.String())
	}
	if (timer || mode == "mixed") && !timerDone || mode == "mixed" && !commandDone {
		t.Fatal("lost tool terminal event")
	}
	t.Log(mode, ends, text.String())
}
