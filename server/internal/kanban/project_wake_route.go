package kanban

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Project Router P2 任务唤醒路由（G-WTQ）：只按 ProjectCutover.ResolveTask
// 查到的当前归属分组；空绑定继续旧投递，冻结或失去绑定时不投递、不改投。

type taskWakeRouteKind string

const (
	taskWakeRouteLegacy  taskWakeRouteKind = "legacy"
	taskWakeRouteProject taskWakeRouteKind = "project"
)

type taskWakeTargetRoute struct {
	kind  taskWakeRouteKind
	state ProjectCutoverState
	main  ProjectContext
}

type taskWakeTargetKey struct {
	kind         taskWakeRouteKind
	session      string
	projectID    string
	contextKey   string
	ownerID      string
	nodeID       string
	rootInstance string
	revision     int64
}

type taskWakeGroupKey struct {
	target  taskWakeTargetKey
	request string
}

type routedTaskWakeRow struct {
	row   taskWakeRow
	route taskWakeTargetRoute
}

func (s *Service) routeTaskWake(ctx context.Context, store *TaskStore, taskID string) (taskWakeTargetRoute, bool, error) {
	state, err := store.ProjectCutover().ResolveTask(ctx, store.root.ID, taskID)
	if err != nil {
		if taskWakeCutoverHold(err) {
			return taskWakeTargetRoute{}, false, nil
		}
		return taskWakeTargetRoute{}, false, err
	}
	if state.Phase != ProjectCutoverPhaseActive {
		return taskWakeTargetRoute{}, false, nil
	}
	if state.Binding == (ProjectContext{}) {
		return taskWakeTargetRoute{kind: taskWakeRouteLegacy, state: state}, true, nil
	}
	switch state.Owner {
	case ProjectCutoverSideLegacy:
		return taskWakeTargetRoute{kind: taskWakeRouteLegacy, state: state}, true, nil
	case ProjectCutoverSideProject:
		main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
		if err != nil {
			if taskWakeCutoverHold(err) {
				return taskWakeTargetRoute{}, false, nil
			}
			return taskWakeTargetRoute{}, false, err
		}
		return taskWakeTargetRoute{kind: taskWakeRouteProject, state: state, main: main}, true, nil
	default:
		return taskWakeTargetRoute{}, false, nil
	}
}

func taskWakeCutoverHold(err error) bool {
	return errors.Is(err, ErrProjectCutoverFrozen) ||
		errors.Is(err, ErrProjectCutoverWrongOwner) ||
		errors.Is(err, ErrProjectCutoverGenerationConflict) ||
		errors.Is(err, ErrProjectCutoverClaimConflict) ||
		errors.Is(err, ErrProjectCutoverBindingMismatch) ||
		errors.Is(err, ErrProjectCutoverTargetMismatch) ||
		errors.Is(err, ErrProjectCutoverTaskNotFound)
}

func taskWakeGroupKeyFor(route taskWakeTargetRoute, row taskWakeRow) taskWakeGroupKey {
	k := taskWakeGroupKey{request: row.request}
	if route.kind == taskWakeRouteProject {
		m := route.main
		k.target = taskWakeTargetKey{
			kind: taskWakeRouteProject, session: m.SessionKey,
			projectID: m.ProjectID, contextKey: m.ContextKey, ownerID: m.OwnerID,
			nodeID: m.NodeID, rootInstance: m.RootInstance, revision: m.Revision,
		}
		return k
	}
	k.target = taskWakeTargetKey{kind: taskWakeRouteLegacy, session: row.target.SessionKey}
	return k
}

func (s *Service) dispatchRoutedTaskWakes(ctx context.Context, store *TaskStore,
	routed []routedTaskWakeRow, now time.Time, deliver TaskWakeDelivery) error {
	groups := map[taskWakeGroupKey][]routedTaskWakeRow{}
	var order []taskWakeGroupKey
	for _, item := range routed {
		k := taskWakeGroupKeyFor(item.route, item.row)
		if len(groups[k]) == 0 {
			order = append(order, k)
		}
		groups[k] = append(groups[k], item)
	}
	var errs []error
	for _, k := range order {
		if err := s.dispatchRoutedTaskWakeGroup(ctx, store, groups[k], now, deliver); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) dispatchRoutedTaskWakeGroup(ctx context.Context, store *TaskStore,
	items []routedTaskWakeRow, now time.Time, deliver TaskWakeDelivery) error {
	if len(items) == 0 {
		return nil
	}
	rows := make([]taskWakeRow, len(items))
	for i := range items {
		rows[i] = items[i].row
	}
	request, err := stampRoutedTaskWakeRequest(ctx, store, rows, now)
	if err != nil {
		return err
	}
	first := rows[0]
	batch := TaskWakeBatch{
		TaskWakeTarget: first.target, RootID: store.root.ID, RequestID: request,
	}
	for i := range rows {
		rows[i].RootID = store.root.ID
		if rows[i].Version == "" && rows[i].Phase != "" {
			rows[i].Version = rows[i].cursor
		}
		batch.Events = append(batch.Events, rows[i].TaskWakeEvent)
	}
	claims, resolved, hasResolved, hold, err := claimTaskWakeGroup(ctx, store, items, request)
	if err != nil {
		return err
	}
	if hold {
		return nil
	}
	if hasResolved {
		if err := settleTaskWakeClaims(ctx, store, claims, resolved, nil); err != nil {
			return err
		}
		return store.settleTaskWakes(ctx, rows, request, now, resolved, false, "")
	}
	if items[0].route.kind == taskWakeRouteProject {
		return s.deliverProjectWakeGroup(ctx, store, items[0].route.main, rows, claims, batch, now)
	}
	return s.deliverLegacyWakeGroup(ctx, store, rows, claims, batch, now, deliver)
}

func stampRoutedTaskWakeRequest(ctx context.Context, store *TaskStore,
	rows []taskWakeRow, now time.Time) (string, error) {
	if rows[0].request != "" {
		return rows[0].request, nil
	}
	request := newID("taskwake")
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	stamp := formatProjectWaitTime(now)
	for _, r := range rows {
		if err := updateTaskWake(ctx, tx, `UPDATE project_wait_wakeups SET status='claimed',claimed_by=?,claimed_at=?,updated_at=?
 WHERE wakeup_id=? AND status='pending' AND claimed_by=''`, request, stamp, stamp, r.wakeID); err != nil {
			return "", fmt.Errorf("task wake: claim request: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return request, nil
}
