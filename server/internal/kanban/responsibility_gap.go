package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 4b 责任缺口扫描与路由（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 扫描只读本地事实：未结的收件委托、到期的责任动作记录、预算延后到期的结算
// 事件。每条缺口按原授权范围路由回原会话（有 SessionKey 时）或项目 Router，
// 不跨 root/project 接管；派发记录按缺口号与变化版本去重，状态没变时零模型
// 调用。

type ProjectGapFilter struct {
	RootID    string `json:"root_id"`
	ProjectID string `json:"project_id,omitempty"`
}

type ProjectGapRoute struct {
	GapID           string `json:"gap_id"`
	ActionID        string `json:"action_id"`
	ActionNo        int64  `json:"action_no,omitempty"`
	Kind            string `json:"kind"`
	DestinationKind string `json:"destination_kind"`
	DestinationRef  string `json:"destination_ref"`
	RootID          string `json:"root_id"`
	ProjectID       string `json:"project_id,omitempty"`
	SessionKey      string `json:"session_key,omitempty"`
	Version         string `json:"version"`
}

type ProjectGapDispatcher interface {
	Dispatch(ctx context.Context, route ProjectGapRoute) error
}

func projectGapDestination(sessionKey, projectID, rootID string) (string, string) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey != "" {
		return "session", sessionKey
	}
	ref := strings.TrimSpace(projectID)
	if ref == "" {
		ref = strings.TrimSpace(rootID)
	}
	return "project_router", ref
}

func (s *TaskStore) gapRootID(filter ProjectGapFilter) string {
	rootID := strings.TrimSpace(filter.RootID)
	if rootID == "" && s != nil && s.root.ID != "" {
		rootID = s.root.ID
	}
	return rootID
}

// ScanResponsibilityGaps 返回当前所有需要处理的缺口，不触发派发/模型调用。
func (s *TaskStore) ScanResponsibilityGaps(ctx context.Context, now time.Time, filter ProjectGapFilter) ([]ProjectGapRoute, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("responsibility gap: store not initialized")
	}
	rootID := s.gapRootID(filter)
	if rootID == "" {
		return nil, errors.New("responsibility gap: root id required")
	}
	projectID := strings.TrimSpace(filter.ProjectID)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	var routes []ProjectGapRoute

	// 1. 未结委托：received/consumed 尚未 processed/revoked。
	inbox := NewProjectInboxStore(s.db)
	if s.now != nil {
		inbox.now = s.now
	}
	receipts, err := inbox.ListReceipts(ctx, ProjectInboxScope{RootID: rootID, ProjectID: projectID}, "")
	if err != nil {
		return nil, err
	}
	for _, receipt := range receipts {
		if receipt.State != ProjectInboxReceived && receipt.State != ProjectInboxConsumed {
			continue
		}
		// ListReceipts 已按 project_id 过滤；这里再钉一次，防未来过滤口径漂移。
		if projectID != "" && receipt.ProjectID != projectID {
			continue
		}
		destKind, destRef := projectGapDestination(receipt.SessionKey, receipt.ProjectID, rootID)
		version := fmt.Sprintf("inbox:%s:%s:%s:%s:%d",
			receipt.State, receipt.TurnID,
			receipt.ReceivedAt.UTC().Format(time.RFC3339Nano),
			receipt.ConsumedAt.UTC().Format(time.RFC3339Nano),
			receipt.BindingVersion)
		routes = append(routes, ProjectGapRoute{
			GapID: "inbox:" + receipt.RequestID, ActionID: receipt.RequestID,
			Kind:            "unresolved_delegation",
			DestinationKind: destKind, DestinationRef: destRef,
			RootID: receipt.RootID, ProjectID: receipt.ProjectID,
			SessionKey: receipt.SessionKey, Version: version,
		})
	}

	// 2. 到期未处理的责任动作。
	recovery := s.ProjectRecovery()
	records, err := recovery.ListResponsibilities(ctx, rootID, projectID)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		if rec.State != ProjectResponsibilityPending {
			continue
		}
		if rec.DueAt.IsZero() || rec.DueAt.After(now) {
			continue
		}
		if projectID != "" && rec.ProjectID != projectID {
			continue
		}
		destKind, destRef := projectGapDestination(rec.SessionKey, rec.ProjectID, rootID)
		version := fmt.Sprintf("responsibility:%s:%s",
			rec.DueAt.UTC().Format(time.RFC3339Nano), rec.UpdatedAt.UTC().Format(time.RFC3339Nano))
		routes = append(routes, ProjectGapRoute{
			GapID: "responsibility:" + rec.ActionID, ActionID: rec.ActionID, ActionNo: rec.ActionNo,
			Kind:            "due_unprocessed",
			DestinationKind: destKind, DestinationRef: destRef,
			RootID: rec.RootID, ProjectID: rec.ProjectID,
			SessionKey: rec.SessionKey, Version: version,
		})
	}

	// 3. 预算延后到期、仍为 pending 的 turn_settled 事件，由项目 Router 核实。
	rs := NewRouterStore(s.db)
	if err := rs.ensureRouterEventTable(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routerEventColumns+`
FROM router_events
WHERE status=? AND kind=? AND last_error=? AND root_id=?
ORDER BY updated_at ASC, id ASC`,
		RouterEventPending, RouterEventTurnSettled, settlementDeferred, rootID)
	if err != nil {
		return nil, fmt.Errorf("responsibility gap: list deferred events: %w", err)
	}
	events, err := scanRouterEvents(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(events) > 0 {
		if err := ensureProjectContextSchema(ctx, s.db); err != nil {
			return nil, err
		}
	}
	for _, ev := range events {
		if ev.UpdatedAt.IsZero() || ev.UpdatedAt.Add(time.Minute).After(now) {
			continue
		}
		// 过滤条件不能作为归属证据。仅按任务已有的唯一项目绑定投递。
		var owner string
		err := s.db.QueryRowContext(ctx, `SELECT MIN(project_id) FROM project_contexts
WHERE root_id=? AND task_id=? AND task_id<>'' AND project_id<>''
HAVING COUNT(DISTINCT project_id)=1`, rootID, ev.TaskID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("responsibility gap: resolve task project: %w", err)
		}
		if projectID != "" && owner != projectID {
			continue
		}
		destKind, destRef := projectGapDestination("", owner, rootID)
		version := fmt.Sprintf("deferred:%s:%s:%d",
			ev.UpdatedAt.UTC().Format(time.RFC3339Nano), ev.TurnID, ev.Attempt)
		routes = append(routes, ProjectGapRoute{
			GapID: "router_event:" + ev.ID, ActionID: ev.ID,
			Kind:            "deferred_settlement",
			DestinationKind: destKind, DestinationRef: destRef,
			RootID: ev.RootID, ProjectID: owner, Version: version,
		})
	}
	return routes, nil
}

// DispatchResponsibilityGaps 把新出现或状态有变化的缺口交给派发器，并持久化
// 已派发版本；相同缺口同一版本不会再次调用派发器（无变化零模型调用）。
func (s *TaskStore) DispatchResponsibilityGaps(
	ctx context.Context,
	now time.Time,
	filter ProjectGapFilter,
	dispatcher ProjectGapDispatcher,
) ([]ProjectGapRoute, error) {
	if dispatcher == nil {
		return nil, errors.New("responsibility gap: dispatcher required")
	}
	if err := s.ProjectRecovery().ensure(); err != nil {
		return nil, err
	}
	routes, err := s.ScanResponsibilityGaps(ctx, now, filter)
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	var dispatched []ProjectGapRoute
	for _, route := range routes {
		var existingVersion string
		err := s.db.QueryRowContext(ctx, `SELECT version FROM project_responsibility_dispatches WHERE gap_id=?`,
			route.GapID).Scan(&existingVersion)
		if err == nil && existingVersion == route.Version {
			continue
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return dispatched, fmt.Errorf("responsibility gap: load dispatch: %w", err)
		}
		if err := dispatcher.Dispatch(ctx, route); err != nil {
			return dispatched, fmt.Errorf("responsibility gap: dispatch %s: %w", route.GapID, err)
		}
		_, err = s.db.ExecContext(ctx, `
INSERT INTO project_responsibility_dispatches
(gap_id, action_id, version, destination_kind, destination_ref, root_id, project_id, dispatched_at)
VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(gap_id) DO UPDATE SET
  action_id=excluded.action_id, version=excluded.version,
  destination_kind=excluded.destination_kind, destination_ref=excluded.destination_ref,
  root_id=excluded.root_id, project_id=excluded.project_id, dispatched_at=excluded.dispatched_at`,
			route.GapID, route.ActionID, route.Version, route.DestinationKind,
			route.DestinationRef, route.RootID, route.ProjectID, formatProjectWaitTime(now))
		if err != nil {
			return dispatched, fmt.Errorf("responsibility gap: record dispatch: %w", err)
		}
		dispatched = append(dispatched, route)
	}
	return dispatched, nil
}
