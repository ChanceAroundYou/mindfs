package api

import (
	"context"
	"strings"
	"sync"
	"time"
)

// TurnWaitStatus is the state a waiting caller observes for a request_id.
type TurnWaitStatus string

const (
	// Sent acknowledges SDK handoff only. No assistant response is implied.
	TurnWaitSent         TurnWaitStatus = "sent"
	TurnWaitQueued       TurnWaitStatus = "queued"
	TurnWaitRunning      TurnWaitStatus = "running"
	TurnWaitCompleted    TurnWaitStatus = "completed"
	TurnWaitFailed       TurnWaitStatus = "failed"
	TurnWaitCancelled    TurnWaitStatus = "cancelled"
	TurnWaitAwaitingUser TurnWaitStatus = "awaiting_user"
)

// TurnWaitOutcome is one slice's answer to a turn wait: either a non-terminal
// status ("queued"/"running") the caller keeps polling, a terminal result with
// reply text, or an ask_user pause.
type TurnWaitOutcome struct {
	Status          TurnWaitStatus `json:"status"`
	ReplyText       string         `json:"reply_text,omitempty"`
	ExchangeSeq     int            `json:"exchange_seq,omitempty"`
	QuestionSummary string         `json:"question_summary,omitempty"`
	Error           string         `json:"error,omitempty"`
	ElapsedMS       int64          `json:"elapsed_ms"`
}

// turnWaitEntry is the per-request lifecycle cell. It is created on
// RegisterTurn, woken on any state change, and retained for turnWaitTTL after a
// terminal outcome so a caller whose fast turn finished before it polled still
// gets the result.
type turnWaitEntry struct {
	rootID     string
	sessionKey string
	requestID  string

	mu      sync.Mutex
	outcome TurnWaitOutcome
	done    bool
	expires time.Time
	notify  chan struct{}
}

func terminalTurnStatus(status TurnWaitStatus) bool {
	switch status {
	case TurnWaitSent, TurnWaitCompleted, TurnWaitFailed, TurnWaitCancelled, TurnWaitAwaitingUser:
		return true
	default:
		return false
	}
}

// turnWaitKey is the registry key. request_id is unique enough on its own, but
// root+session disambiguates callers reusing short ids across sessions.
func turnWaitKey(rootID, sessionKey, requestID string) string {
	return strings.TrimSpace(rootID) + "|" + strings.TrimSpace(sessionKey) + "|" + strings.TrimSpace(requestID)
}

func (h *StreamHub) turnWaitersLocked() map[string]*turnWaitEntry {
	if h.turnWaiters == nil {
		h.turnWaiters = make(map[string]*turnWaitEntry)
	}
	return h.turnWaiters
}

// RegisterTurn opens a wait cell for request_id, seeded as queued or running.
func (h *StreamHub) RegisterTurn(rootID, sessionKey, requestID string, queued bool) {
	if blank(requestID) {
		return
	}
	status := TurnWaitRunning
	if queued {
		status = TurnWaitQueued
	}
	entry := &turnWaitEntry{
		rootID:     rootID,
		sessionKey: sessionKey,
		requestID:  requestID,
		outcome:    TurnWaitOutcome{Status: status},
		notify:     make(chan struct{}),
	}
	key := turnWaitKey(rootID, sessionKey, requestID)
	h.mu.Lock()
	h.turnWaitersLocked()[key] = entry
	h.mu.Unlock()
}

// MarkTurnRunning flips a queued turn to running once it is dispatched.
func (h *StreamHub) MarkTurnRunning(rootID, sessionKey, requestID string) {
	h.setTurnOutcome(rootID, sessionKey, requestID, func(o TurnWaitOutcome) TurnWaitOutcome {
		if o.Status == TurnWaitQueued {
			o.Status = TurnWaitRunning
		}
		return o
	}, false)
}

// MarkTurnAwaitingUser wakes the actively running turn on (rootID, sessionKey)
// with an ask_user pause. Queued turns that have not started yet are left
// untouched so they can still run and report their own outcomes later.
func (h *StreamHub) MarkTurnAwaitingUser(rootID, sessionKey, questionSummary string) {
	h.mu.RLock()
	entries := make([]*turnWaitEntry, 0, 1)
	for _, entry := range h.turnWaiters {
		if entry.rootID == rootID && entry.sessionKey == sessionKey && entry.isRunning() {
			entries = append(entries, entry)
		}
	}
	h.mu.RUnlock()
	for _, entry := range entries {
		h.finishEntry(entry, TurnWaitOutcome{
			Status:          TurnWaitAwaitingUser,
			QuestionSummary: strings.TrimSpace(questionSummary),
		})
	}
}

// FinishTurn records a terminal (or intermediate) outcome and wakes waiters.
func (h *StreamHub) FinishTurn(rootID, sessionKey, requestID string, outcome TurnWaitOutcome) {
	h.mu.RLock()
	entry := h.turnWaiters[turnWaitKey(rootID, sessionKey, requestID)]
	h.mu.RUnlock()
	if entry == nil {
		return
	}
	if terminalTurnStatus(outcome.Status) {
		h.finishEntry(entry, outcome)
		return
	}
	h.pokeEntry(entry, outcome)
}

func (h *StreamHub) setTurnOutcome(rootID, sessionKey, requestID string, mutate func(TurnWaitOutcome) TurnWaitOutcome, terminal bool) {
	h.mu.RLock()
	entry := h.turnWaiters[turnWaitKey(rootID, sessionKey, requestID)]
	h.mu.RUnlock()
	if entry == nil {
		return
	}
	if terminal {
		h.finishEntry(entry, mutate(entry.snapshot()))
		return
	}
	h.pokeEntry(entry, mutate(entry.snapshot()))
}

// finishEntry records a terminal outcome, retains it for turnWaitTTL and wakes
// every waiter.
func (h *StreamHub) finishEntry(entry *turnWaitEntry, outcome TurnWaitOutcome) {
	entry.mu.Lock()
	if entry.done {
		entry.mu.Unlock()
		return
	}
	entry.outcome = outcome
	entry.done = true
	entry.expires = time.Now().Add(turnWaitTTL)
	close(entry.notify)
	entry.mu.Unlock()
}

// pokeEntry updates a non-terminal outcome and wakes waiters without settling.
func (h *StreamHub) pokeEntry(entry *turnWaitEntry, outcome TurnWaitOutcome) {
	entry.mu.Lock()
	if entry.done {
		entry.mu.Unlock()
		return
	}
	entry.outcome = outcome
	close(entry.notify)
	entry.notify = make(chan struct{})
	entry.mu.Unlock()
}

func (e *turnWaitEntry) snapshot() TurnWaitOutcome {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.outcome
}

func (e *turnWaitEntry) isRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.done && e.outcome.Status == TurnWaitRunning
}

// WaitTurn waits up to timeout for a terminal outcome. It returns the current
// (possibly still running) outcome and whether the request_id is known. A
// non-terminal outcome with ok=true means "keep polling"; ok=false means the
// request_id was never registered or its retention window expired.
func (h *StreamHub) WaitTurn(ctx context.Context, rootID, sessionKey, requestID string, timeout time.Duration) (TurnWaitOutcome, bool) {
	key := turnWaitKey(rootID, sessionKey, requestID)
	h.mu.RLock()
	entry := h.turnWaiters[key]
	h.mu.RUnlock()
	if entry == nil {
		return TurnWaitOutcome{}, false
	}
	start := time.Now()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		entry.mu.Lock()
		outcome := entry.outcome
		done := entry.done
		expires := entry.expires
		wait := entry.notify
		entry.mu.Unlock()
		if done {
			if !expires.IsZero() && time.Now().After(expires) {
				h.dropTurnWait(key, entry)
				return TurnWaitOutcome{}, false
			}
			outcome.ElapsedMS = time.Since(start).Milliseconds()
			return outcome, true
		}
		if terminalTurnStatus(outcome.Status) {
			outcome.ElapsedMS = time.Since(start).Milliseconds()
			return outcome, true
		}
		select {
		case <-wait:
		case <-deadline.C:
			entry.mu.Lock()
			outcome = entry.outcome
			done = entry.done
			entry.mu.Unlock()
			if done {
				outcome.ElapsedMS = time.Since(start).Milliseconds()
				return outcome, true
			}
			outcome.ElapsedMS = time.Since(start).Milliseconds()
			if outcome.Status == "" {
				outcome.Status = TurnWaitRunning
			}
			return outcome, true
		case <-ctx.Done():
			outcome.ElapsedMS = time.Since(start).Milliseconds()
			if outcome.Status == "" {
				outcome.Status = TurnWaitRunning
			}
			return outcome, true
		}
	}
}

func (h *StreamHub) dropTurnWait(key string, entry *turnWaitEntry) {
	h.mu.Lock()
	if h.turnWaiters[key] == entry {
		delete(h.turnWaiters, key)
	}
	h.mu.Unlock()
}
