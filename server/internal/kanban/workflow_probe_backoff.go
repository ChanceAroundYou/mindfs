package kanban

import (
	"context"
	"fmt"
	"time"
)

// BackoffPolicy represents exponential backoff configuration.
type BackoffPolicy struct {
	InitialDelay time.Duration
	MaxDelay     time.Duration
	Multiplier   float64
}

// DefaultBackoffPolicy returns the default backoff policy for SQLITE_BUSY.
func DefaultBackoffPolicy() BackoffPolicy {
	return BackoffPolicy{
		InitialDelay: 1 * time.Second,
		MaxDelay:     30 * time.Second,
		Multiplier:   2.0,
	}
}

// BackoffState tracks backoff state for a probe/reconcile loop.
type BackoffState struct {
	LastBackoffAt time.Time
	BackoffCount  int
	CurrentDelay  time.Duration
}

// CalculateBackoffDelay calculates the next backoff delay.
func (bp *BackoffPolicy) CalculateBackoffDelay(state *BackoffState) time.Duration {
	if state.BackoffCount == 0 {
		return bp.InitialDelay
	}

	delay := float64(bp.InitialDelay) * pow(bp.Multiplier, float64(state.BackoffCount))
	if time.Duration(delay) > bp.MaxDelay {
		return bp.MaxDelay
	}
	return time.Duration(delay)
}

// ShouldBackoff checks if we should wait before next attempt.
func (bp *BackoffPolicy) ShouldBackoff(state *BackoffState) bool {
	if state.BackoffCount == 0 {
		return false
	}
	return time.Now().Before(state.LastBackoffAt.Add(state.CurrentDelay))
}

// RecordBackoff records a backoff event.
func (bp *BackoffPolicy) RecordBackoff(state *BackoffState) {
	state.BackoffCount++
	state.LastBackoffAt = time.Now()
	state.CurrentDelay = bp.CalculateBackoffDelay(state)
}

// ResetBackoff resets the backoff state after success.
func (bp *BackoffPolicy) ResetBackoff(state *BackoffState) {
	state.BackoffCount = 0
	state.LastBackoffAt = time.Time{}
	state.CurrentDelay = bp.InitialDelay
}

// pow raises base to exponent (simple implementation for positive integer exponents).
func pow(base, exp float64) float64 {
	if exp == 0 {
		return 1
	}
	result := base
	for i := float64(1); i < exp; i++ {
		result *= base
	}
	return result
}

// GetBackoffState retrieves backoff state from database.
func (s *TaskStore) GetBackoffState(ctx context.Context, probeType string) (*BackoffState, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT last_backoff_at, backoff_count, current_delay_seconds
		 FROM probe_backoff_state
		 WHERE probe_type = ?`,
		probeType,
	)

	var state BackoffState
	var lastBackoffAt *string
	var currentDelaySeconds *int

	err := row.Scan(&lastBackoffAt, &state.BackoffCount, &currentDelaySeconds)
	if err != nil {
		// No state exists - return default
		return &BackoffState{
			BackoffCount:  0,
			CurrentDelay:  1 * time.Second,
		}, nil
	}

	if lastBackoffAt != nil && *lastBackoffAt != "" {
		state.LastBackoffAt, _ = time.Parse(time.RFC3339, *lastBackoffAt)
	}
	if currentDelaySeconds != nil && *currentDelaySeconds > 0 {
		state.CurrentDelay = time.Duration(*currentDelaySeconds) * time.Second
	}

	return &state, nil
}

// SaveBackoffState saves backoff state to database.
func (s *TaskStore) SaveBackoffState(ctx context.Context, probeType string, state *BackoffState) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO probe_backoff_state (probe_type, last_backoff_at, backoff_count, current_delay_seconds)
		 VALUES (?, ?, ?, ?)`,
		probeType,
		state.LastBackoffAt.Format(time.RFC3339),
		state.BackoffCount,
		int(state.CurrentDelay.Seconds()),
	)
	if err != nil {
		return fmt.Errorf("save backoff state: %w", err)
	}
	return nil
}