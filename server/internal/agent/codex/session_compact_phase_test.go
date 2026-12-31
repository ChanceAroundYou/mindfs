package codex

import (
	"context"
	"encoding/json"
	"testing"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	sdktypes "github.com/fanwenlin/codex-go-sdk/types"
	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/types"
)

func compactPhaseStream(t *testing.T, s *session, events ...sdk.ThreadEvent) streamOutcome {
	t.Helper()
	ch := make(chan sdk.ThreadEvent, len(events))
	for _, event := range events {
		ch <- event
	}
	close(ch)
	outcome, err := s.handleTurnEvents(context.Background(), ch)
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func compactUsage(total string) sdk.ThreadEvent {
	return &sdk.RawEvent{Type: "thread.tokenUsage.updated", Raw: json.RawMessage(`{"tokenUsage":{"last":{"totalTokens":` + total + `},"modelContextWindow":475000}}`)}
}

func TestCompactStreamPhases(t *testing.T) {
	cases := []struct {
		name        string
		item        sdk.ThreadItem
		id, summary string
	}{
		{"compacted", &sdk.CompactedItem{ID: "c1", Summary: "summary"}, "c1", "summary"},
		{"unknown", &sdktypes.UnknownItem{Type: "contextCompaction", Raw: json.RawMessage(`{"id":"c1","summary":"summary"}`)}, "c1", "summary"},
		{"typed", fakeCompactItem{typ: "contextCompaction"}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var notices []types.CompactNotice
			var observations []fold.WindowObservation
			calls := 0
			s := &session{threadID: "thread", onCompact: func(string) { calls++ }}
			s.OnUpdate(func(e types.Event) {
				if n, ok := e.Data.(types.CompactNotice); ok {
					notices = append(notices, n)
				}
			})
			s.SetContextWindowObserver(windowObserverFunc(func(o fold.WindowObservation) { observations = append(observations, o) }))
			compactPhaseStream(t, s, compactUsage("100"))
			out := compactPhaseStream(t, s, &sdk.ItemStartedEvent{Item: tc.item}, &sdk.ItemUpdatedEvent{Item: tc.item})
			if calls != 0 || len(observations) != 1 || out.CompactionCompleted || s.contextWindow.TotalTokens != 100 {
				t.Fatalf("progress altered completion state: calls=%d observations=%+v outcome=%+v window=%+v", calls, observations, out, s.contextWindow)
			}
			for _, n := range notices {
				if n.Status != "running" {
					t.Fatalf("progress notice = %+v", n)
				}
			}
			if tc.id != "" && len(notices) != 2 {
				t.Fatalf("progress notices = %+v", notices)
			}
			out = compactPhaseStream(t, s, &sdk.ItemCompletedEvent{Item: tc.item})
			if !out.CompactionCompleted || calls != 1 || len(observations) != 2 || !observations[1].Reset {
				t.Fatalf("completion: calls=%d observations=%+v outcome=%+v", calls, observations, out)
			}
			n := notices[len(notices)-1]
			if n.Status != "complete" || n.ID != tc.id || n.Summary != tc.summary {
				t.Fatalf("completion notice = %+v", n)
			}
			if s.contextWindow.TotalTokens != 0 || s.contextWindow.ModelContextWindow != 475000 {
				t.Fatalf("window = %+v", s.contextWindow)
			}
		})
	}
}

func TestCompactStreamCompletionAndTurnUsage(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "no new usage", true: "new usage"}[fresh], func(t *testing.T) {
			calls := 0
			var done types.MessageDone
			s := &session{threadID: "thread", onCompact: func(string) { calls++ }}
			s.OnUpdate(func(e types.Event) {
				if d, ok := e.Data.(types.MessageDone); ok {
					done = d
				}
			})
			events := []sdk.ThreadEvent{compactUsage("100"), &sdk.ItemCompletedEvent{Item: &sdk.CompactedItem{ID: "a"}}, &sdk.ItemCompletedEvent{Item: &sdk.CompactedItem{ID: "b"}}}
			if fresh {
				events = append(events, compactUsage("20"))
			}
			events = append(events, &sdk.TurnCompletedEvent{Usage: sdk.Usage{InputTokens: 30, OutputTokens: 4}})
			out := compactPhaseStream(t, s, events...)
			want := 0
			if fresh {
				want = 20
			}
			if !out.TurnCompleted || !out.CompactionCompleted || calls != 2 || done.ContextWindow.TotalTokens != want || done.ContextWindow.ModelContextWindow != 475000 || done.TokenUsage == nil || done.TokenUsage.InputTokens != 30 || done.TokenUsage.OutputTokens != 4 {
				t.Fatalf("out=%+v calls=%d done=%+v", out, calls, done)
			}
		})
	}
}

func TestCompactModelInvalidationRetainsWindowUsage(t *testing.T) {
	s := &session{threadID: "thread"}
	compactPhaseStream(t, s, compactUsage("100"))
	s.invalidateWindow()
	if s.contextWindow.TotalTokens != 100 || s.contextWindow.ModelContextWindow != 475000 || !s.ContextWindowReport().Reset {
		t.Fatalf("window=%+v report=%+v", s.contextWindow, s.ContextWindowReport())
	}
}

func TestCompactSendStreamCompletionBoundaries(t *testing.T) {
	cases := []struct {
		name, prompt string
		lines        []string
		wantError    bool
		wantCalls    int
	}{
		{"manual interrupted after update", "/compact", []string{`{"type":"item.started","item":{"id":"cmp","type":"contextCompaction"}}`, `{"type":"item.updated","item":{"id":"cmp","type":"contextCompaction"}}`}, true, 0},
		{"manual completed without turn", "/compact", contextCompactionLines(), false, 1},
		{"normal interrupted after completion", "hello", contextCompactionLines(), true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec := &compactTurnExec{lines: tc.lines}
			s := newCompactTurnSession(exec)
			calls := 0
			s.onCompact = func(string) { calls++ }
			err := s.SendMessage(context.Background(), tc.prompt)
			if (err != nil) != tc.wantError || (tc.wantError && !containsUnexpectedStreamEnd(err)) || calls != tc.wantCalls {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
		})
	}
}
