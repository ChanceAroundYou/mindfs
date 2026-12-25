package codex

import (
	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/types"
)

// ContextWindowObserver receives a harness-measured window from the Codex
// usage stream. It is optional so existing session construction stays
// unchanged.
type ContextWindowObserver interface {
	ObserveContextWindow(fold.WindowObservation)
}

// SetContextWindowObserver installs the optional window observer.
func (s *session) SetContextWindowObserver(observer ContextWindowObserver) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.windowObserver = observer
	s.mu.Unlock()
}

// ContextWindowReport returns the latest window observation from this session.
// The report is tagged with its generation and context epoch so late writes
// from an old turn can be discarded by the consumer.
func (s *session) ContextWindowReport() fold.WindowObservation {
	if s == nil {
		return fold.WindowObservation{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.windowReport
}

func (s *session) recordWindowObservation(observation types.ContextWindow) {
	if s == nil {
		return
	}
	generation := fold.NextWindowGeneration()
	observationSource := fold.WindowSourceObserved
	if !fold.ValidWindowTokens(observation.ModelContextWindow) {
		observationSource = fold.WindowSourceUnknown
		observation.ModelContextWindow = 0
	}
	report := fold.WindowObservation{
		WindowTokens: observation.ModelContextWindow,
		UsageTokens:  observation.TotalTokens,
		Source:       observationSource,
		Generation:   generation,
		ContextEpoch: s.windowEpochValue(),
		OwnerKey:     s.sessionKey,
		ThreadID:     s.SessionID(),
	}
	s.mu.Lock()
	s.windowGen = generation
	s.windowReport = report
	s.mu.Unlock()
	if observer := s.getWindowObserver(); observer != nil {
		observer.ObserveContextWindow(report)
	}
}

func (s *session) windowEpochValue() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.windowEpoch
}

func (s *session) getWindowObserver() ContextWindowObserver {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.windowObserver
}

// resetWindowObservation clears a retained window at a native compaction
// boundary without touching usage counters.
func (s *session) resetWindowObservation() {
	if s == nil {
		return
	}
	threadID := s.SessionID()
	generation := fold.NextWindowGeneration()
	s.mu.Lock()
	s.windowEpoch++
	epoch := s.windowEpoch
	report := fold.WindowObservation{Source: fold.WindowSourceUnknown, Generation: generation, ContextEpoch: epoch, OwnerKey: s.sessionKey, ThreadID: threadID, Reset: true}
	s.windowGen = generation
	s.windowReport = report
	s.mu.Unlock()
	if observer := s.getWindowObserver(); observer != nil {
		observer.ObserveContextWindow(report)
	}
}

// invalidateWindow reports a model or provider switch to the proxy while
// keeping the last observed capacity available for UI display until the next
// usage event arrives.
func (s *session) invalidateWindow() { s.resetWindowObservation() }

// WindowGeneration increments whenever a usage event with a window value is
// observed. It is exported through the report as part of the late-event guard.
func (s *session) WindowGeneration() uint64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.windowGen
}
