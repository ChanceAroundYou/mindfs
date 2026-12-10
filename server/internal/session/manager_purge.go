package session

import (
	"context"
	"errors"
	"strings"
	"time"
)

// PurgeByTypeBefore deletes hidden one-shot sessions (dispatch) that have not
// been touched since cutoff. skip lets the caller keep sessions with a live
// turn; it is consulted per key before anything is removed.
//
// Only internal session types should be passed here: the method deliberately
// has no task/archive awareness and removes transcript, aux and block files
// through the normal delete path.
func (m *Manager) PurgeByTypeBefore(ctx context.Context, typeName string, cutoff time.Time, skip func(key string) bool) ([]string, error) {
	typeName = strings.TrimSpace(typeName)
	if typeName == "" {
		return nil, errors.New("session type required")
	}
	if cutoff.IsZero() {
		return nil, errors.New("cutoff required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.db == nil {
		return nil, nil
	}
	rows, err := m.db.QueryContext(ctx,
		`SELECT key FROM sessions WHERE type = ? AND updated_at < ?`, typeName, cutoff.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	purged := make([]string, 0, len(keys))
	for _, key := range keys {
		if skip != nil && skip(key) {
			continue
		}
		if err := m.deleteSessionUnsafe(key); err != nil {
			// A row removed by a concurrent Delete is already gone; anything else
			// aborts the sweep so the caller sees the real failure.
			if errors.Is(err, errSessionNotFound) {
				continue
			}
			return purged, err
		}
		purged = append(purged, key)
	}
	return purged, nil
}
