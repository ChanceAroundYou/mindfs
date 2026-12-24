package codex

import (
	"encoding/json"
	"testing"

	"mindfs/server/internal/agent/fold"

	codexsdk "github.com/fanwenlin/codex-go-sdk/codex"
	codextypes "github.com/fanwenlin/codex-go-sdk/types"
)

func TestCodexUsageEventReportsMeasuredWindowAndUsageSeparately(t *testing.T) {
	s := &session{threadID: "thread-window"}
	var got fold.WindowObservation
	s.SetContextWindowObserver(windowObserverFunc(func(obs fold.WindowObservation) { got = obs }))

	if !s.handleRawEvent(&codexsdk.RawEvent{
		Type: "thread.tokenUsage.updated",
		Raw:  json.RawMessage(`{"tokenUsage":{"last":{"totalTokens":125},"modelContextWindow":475000}}`),
	}) {
		t.Fatal("usage event was not handled")
	}
	if got.WindowTokens != 475000 || got.UsageTokens != 125 || got.Source != fold.WindowSourceObserved || got.Generation == 0 {
		t.Fatalf("observation = %+v", got)
	}
}

func TestCodexInvalidWindowDoesNotEraseUsage(t *testing.T) {
	s := &session{threadID: "thread-invalid"}
	var got fold.WindowObservation
	s.SetContextWindowObserver(windowObserverFunc(func(obs fold.WindowObservation) { got = obs }))

	if !s.handleRawEvent(&codexsdk.RawEvent{
		Type: "thread.tokenUsage.updated",
		Raw:  json.RawMessage(`{"tokenUsage":{"last":{"totalTokens":90000},"modelContextWindow":-1}}`),
	}) {
		t.Fatal("usage event was not handled")
	}
	if got.WindowTokens != 0 || got.UsageTokens != 90000 || got.Source != fold.WindowSourceUnknown {
		t.Fatalf("observation = %+v", got)
	}
}

func TestCodexCompactionResetsWindowGeneration(t *testing.T) {
	s := &session{threadID: "thread-compact"}
	var got []fold.WindowObservation
	s.SetContextWindowObserver(windowObserverFunc(func(obs fold.WindowObservation) { got = append(got, obs) }))
	s.handleRawEvent(&codexsdk.RawEvent{Type: "thread.tokenUsage.updated", Raw: json.RawMessage(`{"tokenUsage":{"last":{"totalTokens":10},"modelContextWindow":475000}}`)})
	s.handleNonToolItem(&codextypes.UnknownItem{Type: "contextCompaction", Raw: json.RawMessage(`{"id":"cmp"}`)}, false)
	s.handleRawEvent(&codexsdk.RawEvent{Type: "thread.tokenUsage.updated", Raw: json.RawMessage(`{"tokenUsage":{"last":{"totalTokens":20},"modelContextWindow":200000}}`)})
	if len(got) < 3 || !got[1].Reset || got[2].WindowTokens != 200000 || got[2].Generation <= got[0].Generation {
		t.Fatalf("observations = %+v", got)
	}
}

type windowObserverFunc func(fold.WindowObservation)

func (f windowObserverFunc) ObserveContextWindow(obs fold.WindowObservation) { f(obs) }
