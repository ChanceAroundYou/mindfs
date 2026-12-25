package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 8b 单节点、单任务调度归属切换原语（G-WTQ，
// docs/plans/2026-12-23-task-lifecycle.md 的 8b）。
//
// 语义：
//   - 缺记录默认旧方（legacy）活跃；只读 CurrentOwner 不授执行。
//   - 执行必须经 ClaimExecution：按 root/task 与当前 ProjectContext 完整绑定、
//     调度代次 CAS 判定由哪一侧领取，冻结期间两侧新领取一律拒绝。
//   - 冻结后才能转唯一项目负责人（SwitchToProject）或回退旧方
//     （RollbackToLegacy）；两者都要求已结清已认领未确认效果、无在途 Run/任务。
//   - 未决/失联不自动解封：未知结算、缺失权威 Run/绑定、重启后的冻结行都
//     保持阻塞，直到显式结清证据。
//   - 请求中没有任何“安全/已授权”布尔字段；所有事实从服务端 TaskStore 的
//     权威任务、Run、ProjectContext 与本地账本读取。
//
// 主线后续接入点（本单元不改这些文件）：
//   - 旧派发：ActivityService.ApplyRouteActions（activity_route_apply.go），
//     逐动作前后分别 ClaimExecution(side=legacy) / SettleExecution；
//   - 项目动作：ProjectActionSubmit（project_action_submit.go），以执行回执
//     作为证据 ClaimExecution(side=project) / SettleExecution；
//   - 通知端：TaskStore.dispatchTaskWake / Service.sweepTaskWake
//     （task_wake_dispatch.go）与 Service.notifyProjectDialog
//     （project_dialog_dispatch.go），按当前归属方领取投递并结清。

type ProjectCutoverSide string

const (
	ProjectCutoverSideLegacy  ProjectCutoverSide = "legacy"
	ProjectCutoverSideProject ProjectCutoverSide = "project"
)

type ProjectCutoverPhase string

const (
	ProjectCutoverPhaseActive ProjectCutoverPhase = "active"
	ProjectCutoverPhaseFrozen ProjectCutoverPhase = "frozen"
)

type ProjectCutoverClaimState string

const (
	ProjectCutoverClaimClaimed  ProjectCutoverClaimState = "claimed"
	ProjectCutoverClaimResolved ProjectCutoverClaimState = "resolved"
	ProjectCutoverClaimUnknown  ProjectCutoverClaimState = "unknown"
)

type ProjectCutoverOutcome string

const (
	ProjectCutoverOutcomeResolved ProjectCutoverOutcome = "resolved"
	ProjectCutoverOutcomeUnknown  ProjectCutoverOutcome = "unknown"
)

var (
	ErrProjectCutoverInvalidRequest     = errors.New("project cutover: invalid request")
	ErrProjectCutoverStoreNotReady      = errors.New("project cutover: store not initialized")
	ErrProjectCutoverTaskNotFound       = errors.New("project cutover: task not found")
	ErrProjectCutoverTargetMismatch     = errors.New("project cutover: task or project context does not match current authoritative binding")
	ErrProjectCutoverBindingMismatch    = errors.New("project cutover: recorded binding differs from current project context")
	ErrProjectCutoverGenerationConflict = errors.New("project cutover: generation changed")
	ErrProjectCutoverNotFrozen          = errors.New("project cutover: freeze required before ownership transition")
	ErrProjectCutoverFrozen             = errors.New("project cutover: scheduling ownership is frozen")
	ErrProjectCutoverWrongOwner         = errors.New("project cutover: execution side is not the current owner")
	ErrProjectCutoverPendingEffects     = errors.New("project cutover: unresolved execution claims or in-flight work")
	ErrProjectCutoverEvidenceMissing    = errors.New("project cutover: authoritative evidence missing")
	ErrProjectCutoverClaimNotFound      = errors.New("project cutover: execution claim not found")
	ErrProjectCutoverClaimConflict      = errors.New("project cutover: execution claim conflict")
)

type ProjectCutoverStore struct {
	store *TaskStore
}

func (s *TaskStore) ProjectCutover() *ProjectCutoverStore {
	return &ProjectCutoverStore{store: s}
}

func (c *ProjectCutoverStore) requireStore() error {
	if c == nil || c.store == nil || c.store.db == nil {
		return ErrProjectCutoverStoreNotReady
	}
	return nil
}

type ProjectCutoverQuery struct {
	RootID  string
	TaskID  string
	Binding ProjectContext
}

type ProjectCutoverRequest struct {
	RootID             string
	TaskID             string
	Binding            ProjectContext
	ExpectedGeneration int64
}

type ProjectCutoverState struct {
	RootID           string
	TaskID           string
	Binding          ProjectContext
	Owner            ProjectCutoverSide
	Phase            ProjectCutoverPhase
	Generation       int64
	Recorded         bool
	UnresolvedClaims int
	UpdatedAt        time.Time
}

type ProjectCutoverClaim struct {
	RootID          string
	TaskID          string
	EffectID        string
	Side            ProjectCutoverSide
	State           ProjectCutoverClaimState
	Generation      int64
	BindingRevision int64
	BindingHash     string
	EvidenceJSON    string
	RunID           string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Replayed        bool
}

type cutoverRecord struct {
	binding    ProjectContext
	owner      ProjectCutoverSide
	phase      ProjectCutoverPhase
	generation int64
	createdAt  time.Time
	updatedAt  time.Time
}

func normalizeCutoverBinding(binding ProjectContext) (ProjectContext, error) {
	binding = ProjectContext{
		ProjectID: strings.TrimSpace(binding.ProjectID), ContextKey: strings.TrimSpace(binding.ContextKey),
		OwnerID: strings.TrimSpace(binding.OwnerID), NodeID: strings.TrimSpace(binding.NodeID),
		RootID: strings.TrimSpace(binding.RootID), RootInstance: strings.TrimSpace(binding.RootInstance),
		Revision: binding.Revision, TaskID: strings.TrimSpace(binding.TaskID),
		SessionKey: strings.TrimSpace(binding.SessionKey), Ref: binding.Ref,
	}
	if binding.ProjectID == "" || binding.OwnerID == "" || binding.TaskID == "" || binding.SessionKey == "" {
		return ProjectContext{}, fmt.Errorf("%w: incomplete project context binding", ErrProjectCutoverInvalidRequest)
	}
	if err := validateProjectRef(binding.Ref); err != nil {
		return ProjectContext{}, fmt.Errorf("%w: %v", ErrProjectCutoverInvalidRequest, err)
	}
	if binding.Ref.ProjectID != binding.ProjectID || binding.Ref.NodeID != binding.NodeID ||
		binding.Ref.RootID != binding.RootID || binding.Ref.RootInstance != binding.RootInstance ||
		binding.Ref.Revision != binding.Revision {
		return ProjectContext{}, fmt.Errorf("%w: binding fields disagree with ref", ErrProjectCutoverInvalidRequest)
	}
	key, err := normalizeProjectContextKey(binding.ContextKey)
	if err != nil || key != binding.ContextKey {
		return ProjectContext{}, fmt.Errorf("%w: invalid context key", ErrProjectCutoverInvalidRequest)
	}
	if binding.SessionKey != RouterSessionKeyForProjectContext(binding.ProjectID, binding.ContextKey) {
		return ProjectContext{}, fmt.Errorf("%w: session key is not derived from project context", ErrProjectCutoverInvalidRequest)
	}
	return binding, nil
}

func (c *ProjectCutoverStore) normalizeTarget(rootID, taskID string, binding ProjectContext) (string, string, ProjectContext, error) {
	rootID, taskID = strings.TrimSpace(rootID), strings.TrimSpace(taskID)
	if rootID == "" || taskID == "" {
		return "", "", ProjectContext{}, fmt.Errorf("%w: root id and task id required", ErrProjectCutoverInvalidRequest)
	}
	if c.store.root.ID != "" && rootID != c.store.root.ID {
		return "", "", ProjectContext{}, fmt.Errorf("%w: root %q is not local root %q",
			ErrProjectCutoverTargetMismatch, rootID, c.store.root.ID)
	}
	normalized, err := normalizeCutoverBinding(binding)
	if err != nil {
		return "", "", ProjectContext{}, err
	}
	if normalized.RootID != rootID || normalized.TaskID != taskID {
		return "", "", ProjectContext{}, fmt.Errorf("%w: binding targets root/task %s/%s",
			ErrProjectCutoverTargetMismatch, normalized.RootID, normalized.TaskID)
	}
	return rootID, taskID, normalized, nil
}

func projectCutoverBindingDigest(binding ProjectContext) string {
	parts := []string{
		binding.ProjectID, binding.ContextKey, binding.OwnerID, binding.NodeID,
		binding.RootID, binding.RootInstance, fmt.Sprintf("%d", binding.Revision),
		binding.TaskID, binding.SessionKey, binding.Ref.ProjectID, binding.Ref.NodeID,
		binding.Ref.RootID, binding.Ref.RootInstance, fmt.Sprintf("%d", binding.Ref.Revision),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (c *ProjectCutoverStore) clockNow() time.Time {
	if c != nil && c.store != nil && c.store.now != nil {
		return c.store.now().UTC()
	}
	return time.Now().UTC()
}

// verifyCutoverTaskBindingTx 读取权威任务、ProjectContext 和唯一项目负责人。
// 不信任调用方字段之外的任何自证；任一事实缺失或与完整绑定不一致都返回错误。
func verifyCutoverTaskBindingTx(ctx context.Context, tx *sql.Tx, rootID, taskID string, binding ProjectContext) (string, error) {
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskSelectColumns+` FROM tasks WHERE id = ?`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", ErrProjectCutoverTaskNotFound, taskID)
	}
	if err != nil {
		return "", fmt.Errorf("project cutover: load task: %w", err)
	}
	if task.RootID != rootID {
		return "", fmt.Errorf("%w: task root %q != %q", ErrProjectCutoverTargetMismatch, task.RootID, rootID)
	}
	stored, ok, err := lookupProjectContext(ctx, tx, rootID, binding.ProjectID, binding.ContextKey)
	if err != nil {
		return "", err
	}
	if !ok || stored != binding {
		return "", fmt.Errorf("%w: project context is not the current authoritative binding", ErrProjectCutoverTargetMismatch)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_contexts WHERE root_id = ? AND task_id = ?`,
		rootID, taskID).Scan(&count); err != nil {
		return "", fmt.Errorf("project cutover: count task contexts: %w", err)
	}
	if count != 1 {
		return "", fmt.Errorf("%w: %d project contexts bind task %s", ErrProjectCutoverTargetMismatch, count, taskID)
	}
	var ownerID string
	err = tx.QueryRowContext(ctx, `SELECT owner_id FROM project_owners
 WHERE project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=?`,
		binding.ProjectID, binding.NodeID, rootID, binding.RootInstance, binding.Revision).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && ownerID != binding.OwnerID) {
		return "", fmt.Errorf("%w: project %s owner differs", ErrProjectCutoverTargetMismatch, binding.ProjectID)
	}
	if err != nil {
		return "", fmt.Errorf("project cutover: load project owner: %w", err)
	}
	return task.Status, nil
}

func loadCutoverRecordTx(ctx context.Context, tx *sql.Tx, rootID, taskID string) (*cutoverRecord, bool, error) {
	var rec cutoverRecord
	var c ProjectContext
	var revision int64
	var created, updated string
	err := tx.QueryRowContext(ctx, `
SELECT project_id, context_key, owner_id, node_id, root_instance, binding_revision,
       binding_task_id, session_key, root_id, owner_side, phase, generation, created_at, updated_at
FROM project_task_cutover WHERE root_id = ? AND task_id = ?`, rootID, taskID).
		Scan(&c.ProjectID, &c.ContextKey, &c.OwnerID, &c.NodeID, &c.RootInstance, &revision,
			&c.TaskID, &c.SessionKey, &c.RootID, &rec.owner, &rec.phase, &rec.generation, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("project cutover: load state: %w", err)
	}
	c.Revision = revision
	c.Ref = projectRefForContext(c)
	rec.binding = c
	rec.createdAt, rec.updatedAt = parseProjectTime(created), parseProjectTime(updated)
	return &rec, true, nil
}

func projectRefForContext(c ProjectContext) projectref.ProjectRef {
	return projectref.ProjectRef{
		ProjectID: c.ProjectID, NodeID: c.NodeID, RootID: c.RootID,
		RootInstance: c.RootInstance, Revision: c.Revision,
	}
}

func cutoverState(rootID, taskID string, current ProjectContext, rec *cutoverRecord, unresolved int) ProjectCutoverState {
	if rec == nil {
		return ProjectCutoverState{
			RootID: rootID, TaskID: taskID, Binding: current,
			Owner: ProjectCutoverSideLegacy, Phase: ProjectCutoverPhaseActive,
			Generation: 0, Recorded: false, UnresolvedClaims: unresolved,
		}
	}
	return ProjectCutoverState{
		RootID: rootID, TaskID: taskID, Binding: rec.binding,
		Owner: rec.owner, Phase: rec.phase, Generation: rec.generation,
		Recorded: true, UnresolvedClaims: unresolved, UpdatedAt: rec.updatedAt,
	}
}

func countCutoverUnresolvedClaimsTx(ctx context.Context, tx *sql.Tx, rootID, taskID string) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM project_task_cutover_claims
WHERE root_id = ? AND task_id = ? AND state IN ('claimed','unknown')`, rootID, taskID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("project cutover: count unresolved claims: %w", err)
	}
	return n, nil
}

// CurrentOwner 只读对照当前调度归属：不建记录、不授予执行资格。
func (c *ProjectCutoverStore) CurrentOwner(ctx context.Context, q ProjectCutoverQuery) (ProjectCutoverState, error) {
	if err := c.requireStore(); err != nil {
		return ProjectCutoverState{}, err
	}
	rootID, taskID, binding, err := c.normalizeTarget(q.RootID, q.TaskID, q.Binding)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	if err := ensureProjectCutoverSchema(ctx, c.store.db); err != nil {
		return ProjectCutoverState{}, err
	}
	tx, err := c.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	defer tx.Rollback()
	return currentCutoverOwnerTx(ctx, tx, rootID, taskID, binding)
}

func currentCutoverOwnerTx(ctx context.Context, tx *sql.Tx, rootID, taskID string, binding ProjectContext) (ProjectCutoverState, error) {
	if _, err := verifyCutoverTaskBindingTx(ctx, tx, rootID, taskID, binding); err != nil {
		return ProjectCutoverState{}, err
	}
	rec, ok, err := loadCutoverRecordTx(ctx, tx, rootID, taskID)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	if ok && rec.binding != binding {
		return ProjectCutoverState{}, fmt.Errorf("%w: recorded binding is stale", ErrProjectCutoverBindingMismatch)
	}
	unresolved, err := countCutoverUnresolvedClaimsTx(ctx, tx, rootID, taskID)
	if err != nil {
		return ProjectCutoverState{}, err
	}
	return cutoverState(rootID, taskID, binding, rec, unresolved), nil
}
