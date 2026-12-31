package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A consumed wake with an unknown outcome must retain its original receipt,
// while a later change on an independent card remains actionable after restart.
func TestProjectWakeUnknownDoesNotBlockIndependentCard(t *testing.T) {
	f, first, other := multitaskWakePair(t)
	parkProjectAttempt(t, f, first, 7, "blocked")
	f.sweepOK()
	unknown := f.requestFor(first)
	f.agent.set(func(a *lcTaskEventAgent) { a.fail = errors.New("lost result after consumption") })
	msg, err := nextProjectDialogMessage(f.ctx, f.e.store, f.main)
	must(t, err, "first message")
	if err = f.rs.dispatchProjectDialog(f.ctx, f.e.store, f.main, msg); err == nil {
		t.Fatal("expected interrupted turn")
	}
	if f.receipt(unknown).State != ProjectInboxConsumed {
		t.Fatal("unknown result was settled")
	}
	f.restart()
	var prompts []string
	f.agent.set(func(a *lcTaskEventAgent) {
		a.fail = nil
		a.run = func(_ context.Context, req RouterAgentRequest) { prompts = append(prompts, req.Prompt) }
	})
	parkProjectAttempt(t, f, other, 1, "blocked")
	f.advance(time.Minute)
	f.sweepOK()
	request := f.requestFor(other)
	if request == "" || request == unknown {
		t.Fatalf("independent request=%q unknown=%q", request, unknown)
	}
	f.process(request)
	if len(prompts) != 1 || !strings.Contains(prompts[0], "task_id="+other+" reason=node_parked") || strings.Contains(prompts[0], "task_id="+first+" reason=node_parked") {
		t.Fatalf("unexpected independent turn: %v", prompts)
	}
	f.restart()
	for range 3 {
		f.advance(time.Minute)
		f.sweepOK()
	}
	if f.receipt(unknown).State != ProjectInboxConsumed || f.receipt(request).State != ProjectInboxProcessed || len(f.wakes(first)) != 1 || len(f.wakes(other)) != 1 || f.agent.calls.Load() != 2 || len(f.messages()) != 2 {
		t.Fatalf("unexpected replay: unknown=%+v independent=%+v wakes=%d/%d calls=%d messages=%d", f.receipt(unknown), f.receipt(request), len(f.wakes(first)), len(f.wakes(other)), f.agent.calls.Load(), len(f.messages()))
	}
}
