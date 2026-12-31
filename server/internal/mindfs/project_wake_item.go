package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

// ApplyObservation advances the cursor before posting. Retain the prior
// acknowledgement on this exact wait so a filtered item can give it back.
func projectWakeEvidence(r *taskWakeRow) string {
	if r.project == nil || r.ProjectGeneration == 0 {
		return ""
	}
	raw, _ := json.Marshal(map[string]string{"prior_cursor": r.cursor})
	return string(raw)
}

// A missing prior cursor (legacy wake) differs from a recorded empty one
// (first observation). Older idle waits already stored the same evidence.
const projectWakePriorSQL = `CASE WHEN json_valid(w.trigger_evidence_json) THEN
 CASE WHEN json_type(w.trigger_evidence_json,'$.prior_cursor')='text' THEN json_extract(w.trigger_evidence_json,'$.prior_cursor')
 WHEN json_type(w.trigger_evidence_json,'$.prior_idle_cursor')='text' THEN json_extract(w.trigger_evidence_json,'$.prior_idle_cursor') END END`

// A done wake settles the request. Only the retained projection advances
// the item's cursor. Keep the original acknowledgement for legacy rows.
const projectWakeFilteredSQL = `w.trigger_change_version=q.change_version AND w.cursor<>q.change_version AND w.cursor=(` + projectWakePriorSQL + `)`

const projectWakeAcknowledgedSQL = `CASE WHEN ` + projectWakeFilteredSQL + ` THEN w.cursor ELSE q.change_version END`

// Restore only omitted items, in the same transaction that consumes the
// validated projection. The wake and trigger keep the original version for
// receipt matching until settlement, including across a restart.
func restoreFilteredWakeCursors(ctx context.Context, tx *sql.Tx, request string, all, current []projectTaskEventPayloadEvent) error {
	if len(all) == len(current) {
		return nil
	}
	for _, e := range all {
		if e.ProjectGeneration == 0 || slices.Contains(current, e) {
			continue
		}
		_, err := tx.ExecContext(ctx, `UPDATE project_waits AS w SET cursor=COALESCE(`+projectWakePriorSQL+`,w.cursor)
 WHERE trigger_change_version=? AND cursor=trigger_change_version AND wait_id IN (
 SELECT wait_id FROM project_wait_wakeups WHERE claimed_by=? AND status='claimed'
 AND source_kind='task_change' AND source_id=? AND run_id=? AND change_version=? AND reason=?)`,
			e.Version, request, e.TaskID, e.RunID, e.Version, e.Reason)
		if err != nil {
			return err
		}
	}
	return nil
}

// Rechecking eligibility alone can put a filtered item back into a past
// turn when a temporary question disappears. Keep only the intersection of
// the visible items and what the original request actually presented.
func projectPriorWakeProjection(ctx context.Context, store *TaskStore, request string, p projectTaskEventPayload) ([]projectTaskEventPayloadEvent, error) {
	events, err := projectTaskEventProjection(ctx, store.db, p.RootID, p.Events)
	if err != nil || len(p.Events) < 2 || !slices.ContainsFunc(events, func(e projectTaskEventPayloadEvent) bool { return e.ProjectGeneration != 0 }) {
		return events, err
	}
	rows, err := store.db.QueryContext(ctx, `SELECT q.source_id,q.run_id,q.reason,q.change_version
 FROM project_waits w JOIN project_wait_wakeups q ON q.wait_id=w.wait_id
 WHERE w.root_id=? AND w.owner_ref=? AND w.project_id=? AND q.claimed_by=?
 AND q.source_kind='task_change' AND `+projectWakeFilteredSQL, p.RootID, "project-task-wake:"+p.Target.UserID, p.ProjectID, request)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var task, run, reason, version string
		if err = rows.Scan(&task, &run, &reason, &version); err != nil {
			return nil, err
		}
		events = slices.DeleteFunc(events, func(e projectTaskEventPayloadEvent) bool {
			return e.ProjectGeneration != 0 && e.TaskID == task && e.RunID == run && e.Reason == reason && e.Version == version
		})
	}
	return events, rows.Err()
}
