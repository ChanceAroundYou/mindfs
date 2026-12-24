package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 1b 本地归属存储（G-WTQ）：实体引用、负责人镜像、既有授权、
// 本地留言与观察。本地写入与待转发引用同事务落盘（见 project_ownership_forward.go）。

func (o *ProjectOwnership) BindProjectEntity(ctx context.Context, ref projectref.ProjectRef,
	kind, entityID string) (ProjectEntityRef, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return ProjectEntityRef{}, err
	}
	kind, entityID = strings.TrimSpace(kind), strings.TrimSpace(entityID)
	if kind == "" || entityID == "" {
		return ProjectEntityRef{}, fmt.Errorf("%w: entity kind/id required", ErrProjectInvalidRequest)
	}
	now := o.clockNow()
	_, err := o.store.db.ExecContext(ctx, `
INSERT INTO project_entity_refs (
  project_id, node_id, root_id, root_instance, revision, entity_kind, entity_id, created_at
) VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(project_id, node_id, root_id, entity_kind, entity_id) DO UPDATE SET
  root_instance=excluded.root_instance, revision=excluded.revision, created_at=excluded.created_at`,
		ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, kind, entityID, formatProjectTime(now))
	if err != nil {
		return ProjectEntityRef{}, fmt.Errorf("project ownership: bind entity: %w", err)
	}
	return ProjectEntityRef{
		ProjectID: ref.ProjectID, NodeID: ref.NodeID, RootID: ref.RootID, RootInstance: ref.RootInstance,
		Revision: ref.Revision, Kind: kind, EntityID: entityID, CreatedAt: now,
	}, nil
}

func (o *ProjectOwnership) ListProjectEntities(ctx context.Context, projectID string) ([]ProjectEntityRef, error) {
	if err := o.requireStore(); err != nil {
		return nil, err
	}
	rows, err := o.store.db.QueryContext(ctx, `
SELECT project_id, node_id, root_id, root_instance, revision, entity_kind, entity_id, created_at
FROM project_entity_refs WHERE project_id = ? ORDER BY node_id, root_id, entity_kind, entity_id`,
		strings.TrimSpace(projectID))
	if err != nil {
		return nil, fmt.Errorf("project ownership: list entities: %w", err)
	}
	defer rows.Close()
	var out []ProjectEntityRef
	for rows.Next() {
		var item ProjectEntityRef
		var created string
		if err := rows.Scan(&item.ProjectID, &item.NodeID, &item.RootID, &item.RootInstance,
			&item.Revision, &item.Kind, &item.EntityID, &created); err != nil {
			return nil, fmt.Errorf("project ownership: scan entity: %w", err)
		}
		item.CreatedAt = parseProjectTime(created)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (o *ProjectOwnership) PutProjectOwner(ctx context.Context, ref projectref.ProjectRef,
	ownerID string, decisionVersion int64) (ProjectOwner, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return ProjectOwner{}, err
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return ProjectOwner{}, fmt.Errorf("%w: owner required", ErrProjectInvalidRequest)
	}
	now := o.clockNow()
	_, err := o.store.db.ExecContext(ctx, `
INSERT INTO project_owners (
  project_id, owner_id, node_id, root_id, root_instance, revision, decision_version, updated_at
) VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(project_id) DO UPDATE SET
  owner_id=excluded.owner_id, node_id=excluded.node_id, root_id=excluded.root_id,
  root_instance=excluded.root_instance, revision=excluded.revision,
  decision_version=excluded.decision_version, updated_at=excluded.updated_at`,
		ref.ProjectID, ownerID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, decisionVersion,
		formatProjectTime(now))
	if err != nil {
		return ProjectOwner{}, fmt.Errorf("project ownership: put owner: %w", err)
	}
	return ProjectOwner{
		ProjectID: ref.ProjectID, OwnerID: ownerID, NodeID: ref.NodeID, RootID: ref.RootID,
		RootInstance: ref.RootInstance, Revision: ref.Revision, DecisionVersion: decisionVersion, UpdatedAt: now,
	}, nil
}

func (o *ProjectOwnership) ProjectOwner(ctx context.Context, projectID string) (ProjectOwner, bool, error) {
	if err := o.requireStore(); err != nil {
		return ProjectOwner{}, false, err
	}
	var owner ProjectOwner
	var updated string
	err := o.store.db.QueryRowContext(ctx, `
SELECT project_id, owner_id, node_id, root_id, root_instance, revision, decision_version, updated_at
FROM project_owners WHERE project_id = ?`, strings.TrimSpace(projectID)).
		Scan(&owner.ProjectID, &owner.OwnerID, &owner.NodeID, &owner.RootID, &owner.RootInstance,
			&owner.Revision, &owner.DecisionVersion, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectOwner{}, false, nil
	}
	if err != nil {
		return ProjectOwner{}, false, fmt.Errorf("project ownership: load owner: %w", err)
	}
	owner.UpdatedAt = parseProjectTime(updated)
	return owner, true, nil
}

func (o *ProjectOwnership) RecordAuthorizedAction(ctx context.Context, ref projectref.ProjectRef,
	action ProjectAuthorizedAction) error {
	if err := o.requireLocalRef(ref); err != nil {
		return err
	}
	actionID := strings.TrimSpace(action.ActionID)
	if actionID == "" {
		return fmt.Errorf("%w: action id required", ErrProjectInvalidRequest)
	}
	_, err := o.store.db.ExecContext(ctx, `
INSERT INTO project_authorized_actions (
  project_id, node_id, root_id, root_instance, revision, action_id, scope, recorded_at
) VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(project_id, node_id, root_id, action_id) DO UPDATE SET
  root_instance=excluded.root_instance, revision=excluded.revision,
  scope=excluded.scope, recorded_at=excluded.recorded_at`,
		ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, actionID,
		action.Scope, formatProjectTime(o.clockNow()))
	if err != nil {
		return fmt.Errorf("project ownership: record authorized action: %w", err)
	}
	return nil
}

// CheckProjectAction 核对动作是否在既有授权内、且没有被确认停止。
// 断网时这里只读本地事实，不假装能从主控取得新授权。
func (o *ProjectOwnership) CheckProjectAction(ctx context.Context, ref projectref.ProjectRef, actionID string) error {
	return o.checkProjectAction(ctx, ref, actionID, nil)
}

// CheckProjectActionScopes 要求启动所需权限全部落在该动作已登记的范围内。
func (o *ProjectOwnership) CheckProjectActionScopes(ctx context.Context, ref projectref.ProjectRef, actionID string, scopes []string) error {
	if len(scopes) == 0 {
		return ErrProjectActionNotAuthorized
	}
	return o.checkProjectAction(ctx, ref, actionID, scopes)
}

func (o *ProjectOwnership) checkProjectAction(ctx context.Context, ref projectref.ProjectRef, actionID string, scopes []string) error {
	if err := o.requireLocalRef(ref); err != nil {
		return err
	}
	actionID = strings.TrimSpace(actionID)
	if actionID == "" {
		return fmt.Errorf("%w: action id required", ErrProjectInvalidRequest)
	}
	var recorded string
	err := o.store.db.QueryRowContext(ctx, `
SELECT scope FROM project_authorized_actions
WHERE project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND action_id=?`,
		ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, actionID).Scan(&recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrProjectActionNotAuthorized, actionID)
	}
	if err != nil {
		return fmt.Errorf("project ownership: check authorization: %w", err)
	}
	for _, scope := range scopes {
		if strings.TrimSpace(scope) == "" || scope != recorded {
			return ErrProjectActionNotAuthorized
		}
	}
	var one int
	err = o.store.db.QueryRowContext(ctx, `
SELECT 1 FROM project_stops
WHERE project_id=? AND node_id=? AND root_id=? AND action_id=? AND state='confirmed' LIMIT 1`,
		ref.ProjectID, ref.NodeID, ref.RootID, actionID).Scan(&one)
	if err == nil {
		return fmt.Errorf("%w: %s", ErrProjectActionStopped, actionID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("project ownership: check stop: %w", err)
	}
	return nil
}

// RecordProjectMessage 在本地事务里同时写留言与 pending 待转发引用；断网/丢回执
// 时引用保持 pending，因此列表显示尚未送达，直到目标收据回传。
func (o *ProjectOwnership) RecordProjectMessage(ctx context.Context, ref projectref.ProjectRef,
	msg ProjectMessage) (ProjectMessage, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return ProjectMessage{}, err
	}
	if strings.TrimSpace(msg.RequestID) == "" || strings.TrimSpace(msg.Body) == "" {
		return ProjectMessage{}, fmt.Errorf("%w: message request id and body required", ErrProjectInvalidRequest)
	}
	now := o.clockNow()
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = now
	}
	msg.CreatedAt = msg.CreatedAt.UTC()
	payload, err := json.Marshal(msg)
	if err != nil {
		return ProjectMessage{}, fmt.Errorf("project ownership: encode message: %w", err)
	}
	env := newProjectEnvelope(ref, msg.RequestID, projectForwardKindMessage, string(payload), now)
	tx, err := o.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectMessage{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_local_messages (
  request_id, project_id, node_id, root_id, root_instance, revision, task_id, body, created_at
) VALUES (?,?,?,?,?,?,?,?,?)
ON CONFLICT(request_id) DO NOTHING`,
		msg.RequestID, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision,
		msg.TaskID, msg.Body, formatProjectTime(msg.CreatedAt)); err != nil {
		return ProjectMessage{}, fmt.Errorf("project ownership: insert message: %w", err)
	}
	if _, err := ensureProjectForwardTx(ctx, tx, env); err != nil {
		return ProjectMessage{}, err
	}
	row, err := loadProjectMessage(ctx, tx, msg.RequestID)
	if err != nil {
		return ProjectMessage{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectMessage{}, fmt.Errorf("project ownership: commit message: %w", err)
	}
	return row, nil
}

func loadProjectMessage(ctx context.Context, q messageQueueExecer, requestID string) (ProjectMessage, error) {
	var msg ProjectMessage
	var created string
	var state string
	err := q.QueryRowContext(ctx, `
SELECT m.request_id, m.task_id, m.body, m.created_at, COALESCE(f.state, 'pending')
FROM project_local_messages m
LEFT JOIN project_forward_refs f ON f.request_id = m.request_id
WHERE m.request_id = ?`, requestID).Scan(&msg.RequestID, &msg.TaskID, &msg.Body, &created, &state)
	if err != nil {
		return ProjectMessage{}, fmt.Errorf("project ownership: load message: %w", err)
	}
	msg.CreatedAt = parseProjectTime(created)
	msg.ForwardState = state
	msg.Delivered = state == projectForwardDelivered
	return msg, nil
}

func (o *ProjectOwnership) ListProjectMessages(ctx context.Context, ref projectref.ProjectRef) ([]ProjectMessage, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return nil, err
	}
	rows, err := o.store.db.QueryContext(ctx, `
SELECT m.request_id, m.task_id, m.body, m.created_at, COALESCE(f.state, 'pending')
FROM project_local_messages m
LEFT JOIN project_forward_refs f ON f.request_id = m.request_id
WHERE m.project_id=? AND m.node_id=? AND m.root_id=? AND m.root_instance=? AND m.revision=?
ORDER BY m.created_at ASC, m.request_id ASC`,
		ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision)
	if err != nil {
		return nil, fmt.Errorf("project ownership: list messages: %w", err)
	}
	defer rows.Close()
	var out []ProjectMessage
	for rows.Next() {
		var msg ProjectMessage
		var created, state string
		if err := rows.Scan(&msg.RequestID, &msg.TaskID, &msg.Body, &created, &state); err != nil {
			return nil, fmt.Errorf("project ownership: scan message: %w", err)
		}
		msg.CreatedAt = parseProjectTime(created)
		msg.ForwardState = state
		msg.Delivered = state == projectForwardDelivered
		out = append(out, msg)
	}
	return out, rows.Err()
}

// RecordProjectObservation 同事务写观察与 pending 待转发引用。
func (o *ProjectOwnership) RecordProjectObservation(ctx context.Context, ref projectref.ProjectRef,
	obs ProjectObservation) (ProjectObservation, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return ProjectObservation{}, err
	}
	if strings.TrimSpace(obs.RequestID) == "" || strings.TrimSpace(obs.ActionID) == "" {
		return ProjectObservation{}, fmt.Errorf("%w: observation request id/action id required", ErrProjectInvalidRequest)
	}
	now := o.clockNow()
	if obs.CreatedAt.IsZero() {
		obs.CreatedAt = now
	}
	obs.CreatedAt = obs.CreatedAt.UTC()
	payload, err := json.Marshal(obs)
	if err != nil {
		return ProjectObservation{}, fmt.Errorf("project ownership: encode observation: %w", err)
	}
	env := newProjectEnvelope(ref, obs.RequestID, projectForwardKindObservation, string(payload), now)
	tx, err := o.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectObservation{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_local_observations (
  request_id, project_id, node_id, root_id, root_instance, revision, action_id, summary, result_json, created_at
) VALUES (?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(request_id) DO NOTHING`,
		obs.RequestID, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision,
		obs.ActionID, obs.Summary, obs.ResultJSON, formatProjectTime(obs.CreatedAt)); err != nil {
		return ProjectObservation{}, fmt.Errorf("project ownership: insert observation: %w", err)
	}
	if _, err := ensureProjectForwardTx(ctx, tx, env); err != nil {
		return ProjectObservation{}, err
	}
	row, err := loadProjectObservation(ctx, tx, obs.RequestID)
	if err != nil {
		return ProjectObservation{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectObservation{}, fmt.Errorf("project ownership: commit observation: %w", err)
	}
	return row, nil
}

func loadProjectObservation(ctx context.Context, q messageQueueExecer, requestID string) (ProjectObservation, error) {
	var obs ProjectObservation
	var created, state string
	err := q.QueryRowContext(ctx, `
SELECT o.request_id, o.action_id, o.summary, o.result_json, o.created_at, COALESCE(f.state, 'pending')
FROM project_local_observations o
LEFT JOIN project_forward_refs f ON f.request_id = o.request_id
WHERE o.request_id = ?`, requestID).
		Scan(&obs.RequestID, &obs.ActionID, &obs.Summary, &obs.ResultJSON, &created, &state)
	if err != nil {
		return ProjectObservation{}, fmt.Errorf("project ownership: load observation: %w", err)
	}
	obs.CreatedAt = parseProjectTime(created)
	obs.ForwardState = state
	obs.Delivered = state == projectForwardDelivered
	return obs, nil
}

func (o *ProjectOwnership) ListProjectObservations(ctx context.Context, ref projectref.ProjectRef) ([]ProjectObservation, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return nil, err
	}
	rows, err := o.store.db.QueryContext(ctx, `
SELECT o.request_id, o.action_id, o.summary, o.result_json, o.created_at, COALESCE(f.state, 'pending')
FROM project_local_observations o
LEFT JOIN project_forward_refs f ON f.request_id = o.request_id
WHERE o.project_id=? AND o.node_id=? AND o.root_id=? AND o.root_instance=? AND o.revision=?
ORDER BY o.created_at ASC, o.request_id ASC`,
		ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision)
	if err != nil {
		return nil, fmt.Errorf("project ownership: list observations: %w", err)
	}
	defer rows.Close()
	var out []ProjectObservation
	for rows.Next() {
		var obs ProjectObservation
		var created, state string
		if err := rows.Scan(&obs.RequestID, &obs.ActionID, &obs.Summary, &obs.ResultJSON, &created, &state); err != nil {
			return nil, fmt.Errorf("project ownership: scan observation: %w", err)
		}
		obs.CreatedAt = parseProjectTime(created)
		obs.ForwardState = state
		obs.Delivered = state == projectForwardDelivered
		out = append(out, obs)
	}
	return out, rows.Err()
}

func (o *ProjectOwnership) requireStore() error {
	if o == nil || o.store == nil || o.store.db == nil {
		return errors.New("project ownership: store not initialized")
	}
	return nil
}
