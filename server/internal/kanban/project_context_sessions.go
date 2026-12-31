package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ListProjectContextSessions 返回某 root 下全部项目上下文会话，供空闲清扫与
// 项目转录查询；与任务作用域的 router_sessions 物理分表，互不串行。
func (s *RouterStore) ListProjectContextSessions(ctx context.Context, rootID string) ([]*RouterSessionRecord, error) {
	if err := ensureProjectContextSchema(ctx, s.db); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT project_id, context_key, project_owner_id, root_id, session_key, agent, model, effort,
       config_dir, cwd, prompt_hash, status, last_error, last_turn_at,
       authorization_version, turn_id, created_at, updated_at
FROM project_context_sessions WHERE root_id = ? ORDER BY project_id, context_key`,
		strings.TrimSpace(rootID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*RouterSessionRecord, 0)
	for rows.Next() {
		record, err := scanProjectContextSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

// ListProjectMainSessions returns the durable project-main router rows for a root.
// The API uses this small projection to decorate the project header. Hidden router
// sessions must stay out of the ordinary session list.
func (s *Service) ListProjectMainSessions(ctx context.Context, rootID string) ([]*RouterSessionRecord, error) {
	if s == nil {
		return nil, errors.New("kanban service not initialized")
	}
	store, err := s.taskStore(strings.TrimSpace(rootID))
	if err != nil {
		return nil, err
	}
	rows, err := NewRouterStore(store.db).ListProjectContextSessions(ctx, rootID)
	if err != nil {
		return nil, err
	}
	out := make([]*RouterSessionRecord, 0, len(rows))
	for _, row := range rows {
		if row != nil && row.ContextKey == ProjectMainContextKey {
			out = append(out, row)
		}
	}
	return out, nil
}

type projectContextSessionScanner interface {
	Scan(dest ...any) error
}

func scanProjectContextSession(row projectContextSessionScanner) (*RouterSessionRecord, error) {
	var (
		record                              RouterSessionRecord
		lastTurn, created, updated          string
		authorizationVersion                int64
		projectID, contextKey, ownerID      string
		rootID, sessionKey, agentVal, model string
		effort, configDir, cwd, promptHash  string
		status, lastError, turnID           string
	)
	if err := row.Scan(&projectID, &contextKey, &ownerID, &rootID, &sessionKey,
		&agentVal, &model, &effort, &configDir, &cwd, &promptHash, &status, &lastError,
		&lastTurn, &authorizationVersion, &turnID, &created, &updated); err != nil {
		return nil, err
	}
	record.Scope = RouterScopeProject
	record.ProjectID = projectID
	record.ContextKey = contextKey
	record.OwnerID = contextKey
	record.ProjectOwnerID = ownerID
	record.RootID = rootID
	record.SessionKey = sessionKey
	record.Agent = agentVal
	record.Model = model
	record.Effort = effort
	record.ConfigDir = configDir
	record.Cwd = cwd
	record.PromptHash = promptHash
	record.Status = status
	record.LastError = lastError
	record.LastTurnAt = parseRouterTime(lastTurn)
	record.AuthorizationVersion = authorizationVersion
	record.TurnID = turnID
	record.CreatedAt = parseRouterTime(created)
	record.UpdatedAt = parseRouterTime(updated)
	return &record, nil
}

func (s *RouterStore) ProjectContextSession(ctx context.Context, projectID, contextKey string) (*RouterSessionRecord, error) {
	if err := ensureProjectContextSchema(ctx, s.db); err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx, `
SELECT project_id, context_key, project_owner_id, root_id, session_key, agent, model, effort,
       config_dir, cwd, prompt_hash, status, last_error, last_turn_at,
       authorization_version, turn_id, created_at, updated_at
FROM project_context_sessions WHERE project_id = ? AND context_key = ? LIMIT 1`,
		strings.TrimSpace(projectID), strings.TrimSpace(contextKey))
	record, err := scanProjectContextSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return record, err
}

func (s *RouterStore) UpsertProjectContextSession(ctx context.Context, record *RouterSessionRecord) error {
	if record == nil {
		return errors.New("project context session record required")
	}
	if err := ensureProjectContextSchema(ctx, s.db); err != nil {
		return err
	}
	record.ProjectID = strings.TrimSpace(record.ProjectID)
	record.ContextKey = strings.TrimSpace(record.ContextKey)
	record.RootID = strings.TrimSpace(record.RootID)
	record.SessionKey = strings.TrimSpace(record.SessionKey)
	record.ProjectOwnerID = strings.TrimSpace(record.ProjectOwnerID)
	if record.ProjectOwnerID == "" {
		record.ProjectOwnerID = ProjectMainContextKey
	}
	if record.ProjectID == "" || record.ContextKey == "" || record.RootID == "" || record.SessionKey == "" {
		return errors.New("project context session project id, context key, root id and session key required")
	}
	record.Scope = RouterScopeProject
	record.OwnerID = record.ContextKey
	now := time.Now().UTC()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	record.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
INSERT INTO project_context_sessions (
  project_id, context_key, project_owner_id, root_id, session_key, agent, model, effort,
  config_dir, cwd, prompt_hash, status, last_error, last_turn_at,
  authorization_version, turn_id, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(project_id, context_key) DO UPDATE SET
  project_owner_id = excluded.project_owner_id,
  root_id = excluded.root_id,
  session_key = excluded.session_key,
  agent = excluded.agent,
  model = excluded.model,
  effort = excluded.effort,
  config_dir = excluded.config_dir,
  cwd = excluded.cwd,
  prompt_hash = excluded.prompt_hash,
  status = excluded.status,
  last_error = excluded.last_error,
  last_turn_at = excluded.last_turn_at,
  authorization_version = excluded.authorization_version,
  turn_id = excluded.turn_id,
  updated_at = excluded.updated_at`,
		record.ProjectID, record.ContextKey, record.ProjectOwnerID, record.RootID, record.SessionKey,
		record.Agent, record.Model, record.Effort, record.ConfigDir, record.Cwd, record.PromptHash,
		record.Status, record.LastError, formatRouterTime(record.LastTurnAt),
		record.AuthorizationVersion, record.TurnID,
		record.CreatedAt.Format(routerTimeLayout), record.UpdatedAt.Format(routerTimeLayout))
	return err
}

func (s *RouterStore) UpdateProjectContextSessionStatus(ctx context.Context, projectID, contextKey, status, errText string) error {
	if err := ensureProjectContextSchema(ctx, s.db); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE project_context_sessions SET status = ?, last_error = ?, updated_at = ?
WHERE project_id = ? AND context_key = ?`,
		status, errText, time.Now().UTC().Format(routerTimeLayout),
		strings.TrimSpace(projectID), strings.TrimSpace(contextKey))
	return err
}

func (s *RouterStore) DeleteProjectContextSession(ctx context.Context, projectID, contextKey string) error {
	if err := ensureProjectContextSchema(ctx, s.db); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM project_context_sessions WHERE project_id = ? AND context_key = ?`,
		strings.TrimSpace(projectID), strings.TrimSpace(contextKey))
	return err
}

// ProjectContextSessionCoordinatesByKey 反查项目上下文会话属于哪个项目/上下文。
func (s *RouterStore) ProjectContextSessionCoordinatesByKey(ctx context.Context, rootID, sessionKey string) (string, string, bool, error) {
	if err := ensureProjectContextSchema(ctx, s.db); err != nil {
		return "", "", false, err
	}
	var projectID, contextKey string
	err := s.db.QueryRowContext(ctx, `
SELECT project_id, context_key FROM project_context_sessions
WHERE root_id = ? AND session_key = ? LIMIT 1`,
		strings.TrimSpace(rootID), strings.TrimSpace(sessionKey)).Scan(&projectID, &contextKey)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return projectID, contextKey, true, nil
}
