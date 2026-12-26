package claude

import (
	"sync"
	"testing"

	"mindfs/server/internal/agent/fold"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func TestClaudeResultReportsMeasuredWindowAndUsageSeparately(t *testing.T) {
	s := &session{model: "of[1m]"}
	var reports []fold.WindowObservation
	s.SetContextWindowObserver(windowObserverFunc(func(obs fold.WindowObservation) {
		reports = append(reports, obs)
	}))

	s.updateContextWindow(claudeagent.ResultMessage{
		Usage: &claudeagent.NonNullableUsage{InputTokens: 50, CacheReadInputTokens: 4000, CacheCreationInputTokens: 500, OutputTokens: 7},
		ModelUsage: map[string]claudeagent.ModelUsage{
			"of":     {InputTokens: 1000, OutputTokens: 100, ContextWindow: 200000},
			"of[1m]": {InputTokens: 2000, OutputTokens: 200, ContextWindow: 475000},
		},
	})

	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	got := reports[0]
	if got.WindowTokens != 475000 || got.UsageTokens != 4550 || got.Source != fold.WindowSourceObserved || got.Generation == 0 {
		t.Fatalf("report = %+v", got)
	}
}

func TestClaudeInvalidWindowDoesNotEraseUsageOrPreviousWindow(t *testing.T) {
	s := &session{model: "of"}
	var reports []fold.WindowObservation
	s.SetContextWindowObserver(windowObserverFunc(func(obs fold.WindowObservation) {
		reports = append(reports, obs)
	}))
	s.updateContextWindow(claudeagent.ResultMessage{ModelUsage: map[string]claudeagent.ModelUsage{
		"of": {InputTokens: 10, OutputTokens: 2, ContextWindow: 300000},
	}})
	s.updateContextWindow(claudeagent.ResultMessage{ModelUsage: map[string]claudeagent.ModelUsage{
		"of": {InputTokens: 20, OutputTokens: 2, ContextWindow: 0},
	}})

	if s.context.ModelContextWindow != 300000 {
		t.Fatal("invalid observation erased window")
	}
	if len(reports) != 2 {
		t.Fatalf("reports = %d, want 2", len(reports))
	}
	if reports[0].WindowTokens != 300000 || reports[1].WindowTokens != 0 || reports[1].UsageTokens != 20 {
		t.Fatalf("reports = %+v", reports)
	}
	if reports[1].Generation <= reports[0].Generation {
		t.Fatalf("generation did not advance: %d -> %d", reports[0].Generation, reports[1].Generation)
	}
}

func TestClaudeRuntimeModelSwitchInvalidatesPriorWindow(t *testing.T) {
	s := &session{model: "of"}
	s.updateContextWindow(claudeagent.ResultMessage{ModelUsage: map[string]claudeagent.ModelUsage{
		"of": {InputTokens: 10, OutputTokens: 2, ContextWindow: 300000},
	}})
	before := s.windowGeneration
	s.mu.Lock()
	s.model = "of[1m]"
	s.mu.Unlock()
	s.invalidateWindow()
	if s.windowGeneration <= before {
		t.Fatalf("model switch generation did not advance: %d -> %d", before, s.windowGeneration)
	}
}

func TestClaudeWindowObserverReplaysEffectiveResult(t *testing.T) {
	s := &session{model: "of[1m]", sessionKey: "session"}
	result := func(raw string) {
		t.Helper()
		msg, err := claudeagent.ParseMessage([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.handleResultMessage(msg.(claudeagent.ResultMessage), []byte(raw))
	}
	result(`{"type":"result","subtype":"success","modelUsage":{"of[1m]":{"inputTokens":32,"contextWindow":475000}}}`)
	measuredGeneration := s.windowGeneration
	result(`{"type":"result","subtype":"success","modelUsage":{"of[1m]":{"inputTokens":64}}}`)

	var reports []fold.WindowObservation
	observe := windowObserverFunc(func(report fold.WindowObservation) {
		reports = append(reports, report)
	})
	s.SetContextWindowObserver(observe)
	if len(reports) != 1 || reports[0].WindowTokens != 475000 || reports[0].Source != fold.WindowSourceObserved ||
		reports[0].Generation != measuredGeneration || reports[0].ContextEpoch != 0 {
		t.Fatalf("late observer reports = %+v, want original measured result", reports)
	}

	s.SetContextWindowObserver(nil)
	s.invalidateWindow()
	result(`{"type":"result","subtype":"success","modelUsage":{"of[1m]":{"inputTokens":96}}}`)
	reports = nil
	s.SetContextWindowObserver(observe)
	if len(reports) != 1 || !reports[0].Reset || reports[0].WindowTokens != 0 || reports[0].ContextEpoch != 1 {
		t.Fatalf("late observer reports = %+v, want reset in new context epoch", reports)
	}
	result(`{"type":"result","subtype":"success","modelUsage":{"of[1m]":{"inputTokens":128,"contextWindow":300000}}}`)
	if len(reports) != 2 || reports[1].WindowTokens != 300000 || reports[1].ContextEpoch != 1 {
		t.Fatalf("observer reports = %+v, want live measurement in new context epoch", reports)
	}
}

func TestClaudeWindowSourceGenerationAndConcurrentReportsAreUnique(t *testing.T) {
	s := &session{model: "of", sessionKey: "session"}
	var reports []fold.WindowObservation
	s.SetContextWindowObserver(windowObserverFunc(func(obs fold.WindowObservation) { reports = append(reports, obs) }))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s.updateContextWindow(claudeagent.ResultMessage{ModelUsage: map[string]claudeagent.ModelUsage{"of": {ContextWindow: 475000, InputTokens: i + 1}}})
		}(i)
	}
	wg.Wait()
	if len(reports) != 8 {
		t.Fatalf("reports = %d, want 8", len(reports))
	}
	seen := map[uint64]bool{}
	for _, report := range reports {
		if report.Source != fold.WindowSourceObserved || seen[report.Generation] {
			t.Fatalf("invalid/duplicate report: %+v", report)
		}
		seen[report.Generation] = true
	}
}

type windowObserverFunc func(fold.WindowObservation)

func (f windowObserverFunc) ObserveContextWindow(obs fold.WindowObservation) { f(obs) }
