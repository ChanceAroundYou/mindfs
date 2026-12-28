package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 2a 项目唯一负责人与多对话上下文（G-WTQ）。
//
// 项目负责人按 project_id 唯一（默认稳定身份 project-main），项目内主对话
// (project-main) 与任务工作范围 (task-<taskID>) 作为多个稳定上下文挂在同一
// 负责人下；不给每个 Task 另立负责人。会话 key 由 (project_id, context_key)
// 确定性派生，任务作用域的 router_sessions 保持原样。

const ProjectMainContextKey = "project-main"

// ProjectOwnerIndexPort 是复用控制端 ProjectOwnerIndex 的最小端口；生产适配器
// 由 api 层实现（controlsync.ProjectMap.VerifyRef + ProjectOwnerIndex），避免
// kanban 反向 import controlsync 形成环。
type ProjectOwnerIndexPort interface {
	AssignProjectOwner(ref projectref.ProjectRef, ownerID string) error
	BindProjectContext(ref projectref.ProjectRef, contextKey string) error
}

var (
	ErrProjectContextInvalidKey = errors.New("project context: invalid context key")
	ErrProjectOwnerConflict     = errors.New("project context: project already has another owner")
)

// ProjectContext 是项目内一个稳定工作上下文：身份 (ProjectID, ContextKey)，
// 归属唯一负责人 OwnerID。SessionKey 确定可复算，供转录查找与 runtime 复用。
type ProjectContext struct {
	ProjectID    string
	ContextKey   string
	OwnerID      string
	NodeID       string
	RootID       string
	RootInstance string
	Revision     int64
	TaskID       string
	SessionKey   string
	Ref          projectref.ProjectRef
}

type EnsureProjectContextInput struct {
	RootID     string
	Ref        projectref.ProjectRef
	ContextKey string
	OwnerID    string
	TaskID     string
}

// 负责人端口挂在 Service 上的进程内注册表；不改动共享 Service 结构体，
// 主线整合时可直接移到 Service 字段。
var projectOwnerPorts sync.Map

func (s *Service) SetProjectOwnerIndexPort(port ProjectOwnerIndexPort) {
	if s == nil {
		return
	}
	if port == nil {
		projectOwnerPorts.Delete(s)
		return
	}
	projectOwnerPorts.Store(s, port)
}

func (s *Service) projectOwnerIndexPort() ProjectOwnerIndexPort {
	if s == nil {
		return nil
	}
	port, _ := projectOwnerPorts.Load(s)
	if port == nil {
		return nil
	}
	return port.(ProjectOwnerIndexPort)
}

// ProjectTaskContextKey 是任务工作范围的稳定上下文键（同一任务跨轮稳定）。
func ProjectTaskContextKey(taskID string) string {
	return "task-" + strings.TrimSpace(taskID)
}

func normalizeProjectContextKey(contextKey string) (string, error) {
	contextKey = strings.TrimSpace(contextKey)
	if contextKey == "" || len(contextKey) > 128 ||
		strings.ContainsAny(contextKey, `/\`) || strings.Contains(contextKey, "..") ||
		strings.TrimSpace(contextKey) != contextKey ||
		strings.IndexFunc(contextKey, func(r rune) bool {
			return r < 0x20 || r == 0x7f || unicode.IsSpace(r)
		}) >= 0 {
		return "", fmt.Errorf("%w: %q", ErrProjectContextInvalidKey, contextKey)
	}
	return contextKey, nil
}

// RouterSessionKeyForProjectContext 派生路径安全的稳定会话 key：包含项目与
// 上下文，两个项目同名上下文不会撞，也不依赖任务 id。
func RouterSessionKeyForProjectContext(projectID, contextKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(projectID) + "\x00" + strings.TrimSpace(contextKey)))
	return "router-p-" + hex.EncodeToString(sum[:12])
}

// ProjectContextSessionKey 是 RouterSessionKeyForProjectContext 的语义别名。
func ProjectContextSessionKey(projectID, contextKey string) string {
	return RouterSessionKeyForProjectContext(projectID, contextKey)
}

// ProjectContextLaneKey 是上下文级 turnGate/lane 键；与任务 id 命名空间隔离，
// 不同上下文拿不同锁，同上下文严格串行。
func ProjectContextLaneKey(projectID, contextKey string) string {
	return "project-context:" + strings.TrimSpace(projectID) + "\x00" + strings.TrimSpace(contextKey)
}

func (s *Service) EnsureProjectContext(ctx context.Context, in EnsureProjectContextInput) (ProjectContext, error) {
	if s == nil {
		return ProjectContext{}, errors.New("kanban service not initialized")
	}
	rootID := strings.TrimSpace(in.RootID)
	if rootID == "" {
		return ProjectContext{}, errors.New("project context: root_id required")
	}
	ref := in.Ref
	if err := validateProjectRef(ref); err != nil {
		return ProjectContext{}, err
	}
	if strings.TrimSpace(ref.RootID) != rootID {
		return ProjectContext{}, fmt.Errorf("%w: ref root %q does not match service root %q",
			ErrProjectInvalidRef, ref.RootID, rootID)
	}
	contextKey, err := normalizeProjectContextKey(in.ContextKey)
	if err != nil {
		return ProjectContext{}, err
	}
	ownerID := strings.TrimSpace(in.OwnerID)
	if ownerID == "" {
		ownerID = ProjectMainContextKey
	}
	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" && strings.HasPrefix(contextKey, "task-") && len(contextKey) > len("task-") {
		taskID = strings.TrimPrefix(contextKey, "task-")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectContext{}, err
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return ProjectContext{}, fmt.Errorf("project context: schema: %w", err)
	}
	own := NewProjectOwnership(store, ref.NodeID, nil)
	existingOwner, found, err := own.ProjectOwner(ctx, ref.ProjectID)
	if err != nil {
		return ProjectContext{}, err
	}
	if found && existingOwner.OwnerID != ownerID {
		return ProjectContext{}, fmt.Errorf("%w: project %s owned by %q, got %q",
			ErrProjectOwnerConflict, ref.ProjectID, existingOwner.OwnerID, ownerID)
	}
	if port := s.projectOwnerIndexPort(); port != nil {
		if err := port.AssignProjectOwner(ref, ownerID); err != nil {
			return ProjectContext{}, err
		}
		if err := port.BindProjectContext(ref, contextKey); err != nil {
			return ProjectContext{}, err
		}
	}
	if err := putProjectOwnerUnique(ctx, store, ref, ownerID); err != nil {
		return ProjectContext{}, err
	}
	sessionKey := RouterSessionKeyForProjectContext(ref.ProjectID, contextKey)
	now := time.Now().UTC()
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO project_contexts (
  project_id, context_key, owner_id, node_id, root_id, root_instance, revision,
  task_id, session_key, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(project_id, context_key) DO UPDATE SET
  owner_id = excluded.owner_id,
  node_id = excluded.node_id,
  root_id = excluded.root_id,
  root_instance = excluded.root_instance,
  revision = excluded.revision,
  task_id = excluded.task_id,
  session_key = excluded.session_key,
  updated_at = excluded.updated_at`,
		ref.ProjectID, contextKey, ownerID, ref.NodeID, ref.RootID, ref.RootInstance,
		ref.Revision, taskID, sessionKey, formatProjectTime(now), formatProjectTime(now)); err != nil {
		return ProjectContext{}, fmt.Errorf("project context: upsert context: %w", err)
	}
	s.notifyProjectDialog(rootID, ref.ProjectID, contextKey)
	s.notifyProjectDialogSupervisor()
	return ProjectContext{
		ProjectID: ref.ProjectID, ContextKey: contextKey, OwnerID: ownerID,
		NodeID: ref.NodeID, RootID: ref.RootID, RootInstance: ref.RootInstance,
		Revision: ref.Revision, TaskID: taskID, SessionKey: sessionKey, Ref: ref,
	}, nil
}

// putProjectOwnerUnique 在一个事务里保证 project_id 只有一个负责人；已有不同
// 负责人时回滚返回 ErrProjectOwnerConflict，同时保留既有 decision_version。
func putProjectOwnerUnique(ctx context.Context, store *TaskStore, ref projectref.ProjectRef, ownerID string) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := formatProjectTime(time.Now().UTC())
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_owners (
  project_id, owner_id, node_id, root_id, root_instance, revision, decision_version, updated_at
) VALUES (?, ?, ?, ?, ?, ?, 0, ?)
ON CONFLICT(project_id) DO NOTHING`,
		ref.ProjectID, ownerID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, now); err != nil {
		return fmt.Errorf("project context: insert owner: %w", err)
	}
	var existing string
	if err := tx.QueryRowContext(ctx, `SELECT owner_id FROM project_owners WHERE project_id = ?`,
		ref.ProjectID).Scan(&existing); err != nil {
		return fmt.Errorf("project context: load owner: %w", err)
	}
	if strings.TrimSpace(existing) != ownerID {
		return fmt.Errorf("%w: project %s owned by %q, got %q",
			ErrProjectOwnerConflict, ref.ProjectID, existing, ownerID)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE project_owners SET node_id = ?, root_id = ?, root_instance = ?, revision = ?, updated_at = ?
WHERE project_id = ? AND owner_id = ?`,
		ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, now, ref.ProjectID, ownerID); err != nil {
		return fmt.Errorf("project context: refresh owner ref: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("project context: commit owner: %w", err)
	}
	return nil
}

func (s *Service) ResolveProjectContext(ctx context.Context, rootID, projectID, contextKey string) (ProjectContext, bool, error) {
	if s == nil {
		return ProjectContext{}, false, errors.New("kanban service not initialized")
	}
	contextKey, err := normalizeProjectContextKey(contextKey)
	if err != nil {
		return ProjectContext{}, false, err
	}
	store, err := s.taskStore(strings.TrimSpace(rootID))
	if err != nil {
		return ProjectContext{}, false, err
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return ProjectContext{}, false, err
	}
	return lookupProjectContext(ctx, store.db, rootID, projectID, contextKey)
}

func lookupProjectContext(ctx context.Context, db messageQueueExecer, rootID, projectID, contextKey string) (ProjectContext, bool, error) {
	var c ProjectContext
	err := db.QueryRowContext(ctx, `
SELECT project_id, context_key, owner_id, node_id, root_id, root_instance, revision, task_id, session_key
FROM project_contexts WHERE root_id = ? AND project_id = ? AND context_key = ? LIMIT 1`,
		strings.TrimSpace(rootID), strings.TrimSpace(projectID), contextKey).
		Scan(&c.ProjectID, &c.ContextKey, &c.OwnerID, &c.NodeID, &c.RootID, &c.RootInstance,
			&c.Revision, &c.TaskID, &c.SessionKey)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectContext{}, false, nil
	}
	if err != nil {
		return ProjectContext{}, false, fmt.Errorf("project context: resolve: %w", err)
	}
	c.Ref = projectref.ProjectRef{
		ProjectID: c.ProjectID, NodeID: c.NodeID, RootID: c.RootID,
		RootInstance: c.RootInstance, Revision: c.Revision,
	}
	return c, true, nil
}

func (s *Service) ListProjectContexts(ctx context.Context, rootID, projectID string) ([]ProjectContext, error) {
	if s == nil {
		return nil, errors.New("kanban service not initialized")
	}
	store, err := s.taskStore(strings.TrimSpace(rootID))
	if err != nil {
		return nil, err
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, `
SELECT project_id, context_key, owner_id, node_id, root_id, root_instance, revision, task_id, session_key
FROM project_contexts WHERE root_id = ? AND project_id = ? ORDER BY context_key`,
		strings.TrimSpace(rootID), strings.TrimSpace(projectID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProjectContext, 0)
	for rows.Next() {
		var c ProjectContext
		if err := rows.Scan(&c.ProjectID, &c.ContextKey, &c.OwnerID, &c.NodeID, &c.RootID,
			&c.RootInstance, &c.Revision, &c.TaskID, &c.SessionKey); err != nil {
			return nil, err
		}
		c.Ref = projectref.ProjectRef{
			ProjectID: c.ProjectID, NodeID: c.NodeID, RootID: c.RootID,
			RootInstance: c.RootInstance, Revision: c.Revision,
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) ProjectContextForTask(ctx context.Context, rootID, taskID string) (ProjectContext, bool, error) {
	if s == nil {
		return ProjectContext{}, false, errors.New("kanban service not initialized")
	}
	store, err := s.taskStore(strings.TrimSpace(rootID))
	if err != nil {
		return ProjectContext{}, false, err
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return ProjectContext{}, false, err
	}
	var projectID, contextKey string
	var n int
	err = store.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(project_id),''), COALESCE(MIN(context_key),'') FROM project_contexts
WHERE root_id = ? AND task_id = ?`, strings.TrimSpace(rootID), strings.TrimSpace(taskID)).Scan(&n, &projectID, &contextKey)
	if err != nil || n == 0 {
		return ProjectContext{}, false, err
	}
	if n != 1 {
		return ProjectContext{}, false, ErrProjectCutoverTargetMismatch
	}
	return s.ResolveProjectContext(ctx, rootID, projectID, contextKey)
}

func (s *Service) RouterSessionForProjectContext(ctx context.Context, rootID, projectID, contextKey string) (*RouterSessionRecord, error) {
	if s == nil {
		return nil, errors.New("kanban service not initialized")
	}
	c, ok, err := s.ResolveProjectContext(ctx, rootID, projectID, contextKey)
	if err != nil || !ok {
		return nil, err
	}
	store, err := s.taskStore(strings.TrimSpace(rootID))
	if err != nil {
		return nil, err
	}
	return NewRouterStore(store.db).ProjectContextSession(ctx, c.ProjectID, c.ContextKey)
}

func (s *Service) ProjectContextForSessionKey(ctx context.Context, rootID, sessionKey string) (ProjectContext, bool, error) {
	if s == nil {
		return ProjectContext{}, false, errors.New("kanban service not initialized")
	}
	store, err := s.taskStore(strings.TrimSpace(rootID))
	if err != nil {
		return ProjectContext{}, false, err
	}
	projectID, contextKey, ok, err := NewRouterStore(store.db).
		ProjectContextSessionCoordinatesByKey(ctx, rootID, sessionKey)
	if err != nil || !ok {
		return ProjectContext{}, false, err
	}
	return s.ResolveProjectContext(ctx, rootID, projectID, contextKey)
}
