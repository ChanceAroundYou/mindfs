package session

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SessionWake is a single durable scheduled turn for a session.
type SessionWake struct {
	ID         string    `json:"id"`
	DueAt      time.Time `json:"due_at"`
	Prompt     string    `json:"prompt"`
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
	UserID     string    `json:"-"`
	Binding    string    `json:"-"`
	SessionKey string    `json:"-"`
}

const sessionWakeSchema = `CREATE TABLE IF NOT EXISTS session_wakes (
 session_key TEXT PRIMARY KEY, id TEXT NOT NULL, due_at TEXT NOT NULL,
 prompt TEXT NOT NULL, status TEXT NOT NULL, error TEXT NOT NULL DEFAULT '',
 user_id TEXT NOT NULL, binding TEXT NOT NULL
)`

func (m *Manager) PutSessionWake(ctx context.Context, key string, w SessionWake) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return false, err
	}
	r, err := db.ExecContext(ctx, `INSERT INTO session_wakes(session_key,id,due_at,prompt,status,error,user_id,binding) VALUES(?,?,?,?,?,?,?,?)
 ON CONFLICT(session_key) DO UPDATE SET id=excluded.id,due_at=excluded.due_at,prompt=excluded.prompt,status=excluded.status,error=excluded.error,user_id=excluded.user_id,binding=excluded.binding
 WHERE session_wakes.status NOT IN ('waiting','submitted')`, key, w.ID, w.DueAt.UTC().Format(time.RFC3339Nano), w.Prompt, w.Status, w.Error, w.UserID, w.Binding)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

func scanWake(row interface{ Scan(...any) error }) (*SessionWake, error) {
	var w SessionWake
	var due string
	err := row.Scan(&w.SessionKey, &w.ID, &due, &w.Prompt, &w.Status, &w.Error, &w.UserID, &w.Binding)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	w.DueAt, err = time.Parse(time.RFC3339Nano, due)
	return &w, err
}

const wakeColumns = `session_key,id,due_at,prompt,status,error,user_id,binding`

func (m *Manager) GetSessionWake(ctx context.Context, key string) (*SessionWake, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return nil, err
	}
	return scanWake(db.QueryRowContext(ctx, `SELECT `+wakeColumns+` FROM session_wakes WHERE session_key=?`, key))
}

func (m *Manager) ListActiveSessionWakes(ctx context.Context, user string) ([]SessionWake, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT `+wakeColumns+` FROM session_wakes WHERE user_id=? AND status IN ('waiting','submitted')`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []SessionWake
	for rows.Next() {
		w, err := scanWake(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *w)
	}
	return result, rows.Err()
}

func (m *Manager) TransitionSessionWake(ctx context.Context, key, id, from, to, reason string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return false, err
	}
	r, err := db.ExecContext(ctx, `UPDATE session_wakes SET status=?,error=? WHERE session_key=? AND id=? AND status=?`, to, reason, key, id, from)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

// IsSessionNotFound identifies a missing session without conflating storage errors.
func IsSessionNotFound(err error) bool { return errors.Is(err, errSessionNotFound) }

// HasActiveSessionWakeOnDisk serializes discovery with this manager's first DB open.
func (m *Manager) HasActiveSessionWakeOnDisk(ctx context.Context, userID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return HasActiveSessionWakeOnDisk(ctx, m.root, userID)
}
