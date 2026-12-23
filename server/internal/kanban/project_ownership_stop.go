package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 1b 明确停止（G-WTQ）。
//
// 可达目标就地核对项目引用/目标节点后确认停止；离线目标只记 unconfirmed，
// 不能报告已停，也不误停本地在途动作。停止确认后 CheckProjectAction 拒绝该动作。

func (o *ProjectOwnership) RequestProjectStop(ctx context.Context, ref projectref.ProjectRef,
	req ProjectStopRequest) (ProjectStop, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return ProjectStop{}, err
	}
	req.RequestID = strings.TrimSpace(req.RequestID)
	req.ActionID = strings.TrimSpace(req.ActionID)
	req.TargetNodeID = strings.TrimSpace(req.TargetNodeID)
	req.TargetRootID = strings.TrimSpace(req.TargetRootID)
	if req.RequestID == "" || req.ActionID == "" || req.TargetNodeID == "" || req.TargetRootID == "" {
		return ProjectStop{}, fmt.Errorf("%w: stop request/action/target required", ErrProjectInvalidRequest)
	}
	if req.Reachable {
		if req.TargetNodeID != o.nodeID || req.TargetNodeID != ref.NodeID || req.TargetRootID != ref.RootID {
			return ProjectStop{}, fmt.Errorf("%w: target %s/%s, local %s/%s",
				ErrProjectTargetMismatch, req.TargetNodeID, req.TargetRootID, o.nodeID, ref.RootID)
		}
	}
	tx, err := o.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectStop{}, err
	}
	defer tx.Rollback()
	existing, found, err := loadProjectStopByRequest(ctx, tx, req.RequestID)
	if err != nil {
		return ProjectStop{}, err
	}
	if found {
		if !sameProjectStopRequest(existing, ref, req) {
			return ProjectStop{}, fmt.Errorf("%w: %s", ErrProjectRequestConflict, req.RequestID)
		}
		return existing, nil
	}
	now := o.clockNow()
	state := "unconfirmed"
	confirmedAt := ""
	if req.Reachable {
		state = "confirmed"
		confirmedAt = formatProjectTime(now)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_stops (
  request_id, project_id, node_id, root_id, root_instance, revision,
  action_id, target_node_id, target_root_id, state, created_at, confirmed_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		req.RequestID, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision,
		req.ActionID, req.TargetNodeID, req.TargetRootID, state, formatProjectTime(now), confirmedAt); err != nil {
		return ProjectStop{}, fmt.Errorf("project ownership: insert stop: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ProjectStop{}, fmt.Errorf("project ownership: commit stop: %w", err)
	}
	stop := ProjectStop{
		RequestID: req.RequestID, ProjectID: ref.ProjectID, NodeID: ref.NodeID, RootID: ref.RootID,
		RootInstance: ref.RootInstance, Revision: ref.Revision, ActionID: req.ActionID,
		TargetNodeID: req.TargetNodeID, TargetRootID: req.TargetRootID, State: state,
		Confirmed: state == "confirmed", CreatedAt: now,
	}
	if req.Reachable {
		stop.ConfirmedAt = now
	}
	return stop, nil
}

func sameProjectStopRequest(existing ProjectStop, ref projectref.ProjectRef, req ProjectStopRequest) bool {
	return existing.ProjectID == ref.ProjectID && existing.NodeID == ref.NodeID &&
		existing.RootID == ref.RootID && existing.RootInstance == ref.RootInstance &&
		existing.Revision == ref.Revision && existing.ActionID == req.ActionID &&
		existing.TargetNodeID == req.TargetNodeID && existing.TargetRootID == req.TargetRootID
}

const projectStopColumns = `request_id, project_id, node_id, root_id, root_instance, revision, ` +
	`action_id, target_node_id, target_root_id, state, created_at, confirmed_at`

func scanProjectStop(scanner interface{ Scan(...any) error }) (ProjectStop, error) {
	var stop ProjectStop
	var created, confirmed string
	if err := scanner.Scan(&stop.RequestID, &stop.ProjectID, &stop.NodeID, &stop.RootID, &stop.RootInstance,
		&stop.Revision, &stop.ActionID, &stop.TargetNodeID, &stop.TargetRootID, &stop.State,
		&created, &confirmed); err != nil {
		return ProjectStop{}, err
	}
	stop.CreatedAt = parseProjectTime(created)
	stop.ConfirmedAt = parseProjectTime(confirmed)
	stop.Confirmed = stop.State == "confirmed"
	return stop, nil
}

func loadProjectStopByRequest(ctx context.Context, q messageQueueExecer, requestID string) (ProjectStop, bool, error) {
	row := q.QueryRowContext(ctx, `SELECT `+projectStopColumns+` FROM project_stops WHERE request_id = ?`, requestID)
	stop, err := scanProjectStop(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectStop{}, false, nil
	}
	if err != nil {
		return ProjectStop{}, false, fmt.Errorf("project ownership: load stop: %w", err)
	}
	return stop, true, nil
}

func (o *ProjectOwnership) ProjectStopStatus(ctx context.Context, requestID string) (ProjectStop, error) {
	if err := o.requireStore(); err != nil {
		return ProjectStop{}, err
	}
	stop, found, err := loadProjectStopByRequest(ctx, o.store.db, strings.TrimSpace(requestID))
	if err != nil {
		return ProjectStop{}, err
	}
	if !found {
		return ProjectStop{}, fmt.Errorf("%w: %s", ErrProjectRequestNotFound, requestID)
	}
	return stop, nil
}

// ListProjectStops 返回项目引用下的全部停止记录（含 unconfirmed）；调用方必须
// 按 Confirmed 区分已确认停止与仅记录，不把离线停止误报成已生效。
func (o *ProjectOwnership) ListProjectStops(ctx context.Context, ref projectref.ProjectRef) ([]ProjectStop, error) {
	if err := o.requireLocalRef(ref); err != nil {
		return nil, err
	}
	rows, err := o.store.db.QueryContext(ctx, `SELECT `+projectStopColumns+` FROM project_stops
WHERE project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=?
ORDER BY created_at ASC, request_id ASC`,
		ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision)
	if err != nil {
		return nil, fmt.Errorf("project ownership: list stops: %w", err)
	}
	defer rows.Close()
	var out []ProjectStop
	for rows.Next() {
		stop, err := scanProjectStop(rows)
		if err != nil {
			return nil, fmt.Errorf("project ownership: scan stop: %w", err)
		}
		out = append(out, stop)
	}
	return out, rows.Err()
}
