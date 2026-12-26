package claude

import (
	"strings"

	"mindfs/server/internal/agent/fold"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

// ContextWindowObserver receives a harness-measured window after a Claude
// ResultMessage. It is optional so existing session construction and one-shot
// callers continue to work unchanged.
type ContextWindowObserver interface {
	ObserveContextWindow(fold.WindowObservation)
}

// SetContextWindowObserver installs the optional window observer. It is a
// separate hook from OnUpdate so a streaming UI handler cannot accidentally
// lose the window observation. Replay the effective report before delivering
// any subsequent result or reset to this observer.
func (s *session) SetContextWindowObserver(observer ContextWindowObserver) {
	if s == nil {
		return
	}
	s.windowReportMu.Lock()
	defer s.windowReportMu.Unlock()
	s.mu.Lock()
	s.windowObserver = observer
	report := s.windowReport
	s.mu.Unlock()
	if observer != nil && report.Generation != 0 {
		observer.ObserveContextWindow(report)
	}
}

func (s *session) notifyContextWindow(report fold.WindowObservation) {
	if s == nil {
		return
	}
	s.mu.RLock()
	observer := s.windowObserver
	s.mu.RUnlock()
	if observer != nil {
		observer.ObserveContextWindow(report)
	}
}

// ContextWindowReport returns the last effective measurement or reset.
func (s *session) ContextWindowReport() fold.WindowObservation {
	if s == nil {
		return fold.WindowObservation{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.windowReport
}

func (s *session) recordContextWindowReport(msg claudeagent.ResultMessage, usageTokens int) {
	if s == nil {
		return
	}
	s.windowReportMu.Lock()
	defer s.windowReportMu.Unlock()
	generation := s.windowGenerationForReport()
	s.mu.Lock()
	epoch := s.windowEpoch
	s.mu.Unlock()

	windowTokens := claudeModelContextWindow(msg, s.CurrentModel())
	report := fold.WindowObservation{
		WindowTokens: windowTokens,
		UsageTokens:  max(0, usageTokens),
		Source:       fold.WindowSourceObserved,
		Generation:   generation,
		ContextEpoch: epoch,
		OwnerKey:     s.sessionKey,
		SessionID:    s.sessionKey,
	}
	if !fold.ValidWindowTokens(windowTokens) {
		report.Source = fold.WindowSourceUnknown
	}
	s.mu.Lock()
	if fold.ValidWindowTokens(windowTokens) {
		s.windowReport = report
		s.context.ModelContextWindow = windowTokens
	}
	s.mu.Unlock()
	s.notifyContextWindow(report)
}

// windowGenerationForReport advances the local generation only when a caller
// has not already reserved one for this report. This keeps two concurrent
// ResultMessages from publishing the same generation.
func (s *session) windowGenerationForReport() uint64 {
	s.windowGeneration = fold.NextWindowGeneration()
	return s.windowGeneration
}

// claudeModelContextWindow extracts one model's capacity from ModelUsage. It
// prefers the current model, then the model with the largest usage sample,
// and rejects negative/non-finite sentinel values. It never treats the
// context-window usage sample as a capacity when that field is missing.
func claudeModelContextWindow(msg claudeagent.ResultMessage, selectedModel string) int {
	selectedModel = strings.TrimSpace(selectedModel)
	if selectedModel != "" {
		for model, usage := range msg.ModelUsage {
			if strings.EqualFold(strings.TrimSpace(model), selectedModel) && fold.ValidWindowTokens(usage.ContextWindow) {
				return usage.ContextWindow
			}
		}
	}
	bestTokens := -1
	windowTokens := 0
	for _, usage := range msg.ModelUsage {
		tokens := usage.InputTokens + usage.OutputTokens
		if tokens > bestTokens {
			bestTokens = tokens
			windowTokens = usage.ContextWindow
		}
	}
	if fold.ValidWindowTokens(windowTokens) {
		return windowTokens
	}
	return 0
}

func (s *session) resetWindowContext() {
	if s == nil {
		return
	}
	s.windowReportMu.Lock()
	defer s.windowReportMu.Unlock()
	s.mu.Lock()
	s.windowEpoch++
	generation := fold.NextWindowGeneration()
	s.windowGeneration = generation
	report := fold.WindowObservation{
		Source: fold.WindowSourceUnknown, Generation: generation, ContextEpoch: s.windowEpoch,
		OwnerKey: s.sessionKey, SessionID: s.sessionKey, Reset: true,
	}
	s.windowReport = report
	s.mu.Unlock()
	s.notifyContextWindow(report)
}

// invalidateWindow reports a runtime model change to the proxy. The display
// capacity is retained until the next usage sample replaces it, while the
// proxy must not use the old generation's measurement for a new model.
func (s *session) invalidateWindow() { s.resetWindowContext() }
