package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Keep a pre-upgrade event for its observed execution, while assigning a new
// identity after a retry that can be shown to start later than that event.
func routerSettlementInstance(ctx context.Context, store *TaskStore, run *Runflow, nodes []RunflowNode) (string, error) {
	if nodes == nil {
		var err error
		nodes, err = store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return "", err
		}
	}
	attempt, started := taskWakeExecutionIdentity(nodes)
	if attempt == "" {
		return run.ID, nil
	}
	// Only project-owned tasks consume settlement receipts by generation.
	// Other observers already receive a separate turn_settled on reopen.
	present, err := projectExecTablePresent(ctx, store.db, "project_task_routes")
	if err != nil || !present {
		return run.ID, err
	}
	route, found, err := loadCutoverRecordTx(ctx, store.db, store.root.ID, run.TaskID)
	if err != nil || !found || route.owner != ProjectCutoverSideProject {
		return run.ID, err
	}
	if err := NewRouterStore(store.db).ensureRouterEventTable(); err != nil {
		return "", err
	}
	var created string
	err = store.db.QueryRowContext(ctx, `SELECT created_at FROM router_events WHERE unique_key=?`, RouterEventUniqueKey(run.TaskID, run.ID, RouterEventRunSettled, run.ID)).Scan(&created)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil {
		previous := parseProjectWaitTime(created)
		if started.IsZero() || previous.IsZero() || !started.After(previous) {
			return run.ID, nil
		}
	}
	return run.ID + ":" + attempt, nil
}

func routerSettlementAttempt(event RouterEvent) string {
	prefix := event.RunID + ":gen:"
	if strings.HasPrefix(event.InstanceKey, prefix) {
		return strings.TrimPrefix(event.InstanceKey, event.RunID+":")
	}
	return ""
}
