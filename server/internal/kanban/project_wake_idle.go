package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
)

// Keep the original single-fact versions (including legacy task_error) and
// the readiness prefix used to recognize an earlier completed plan wake.
const projectIdleErrorSeparator = ":error:"

func projectIdleNotice(plan projectRunFact, lastError string, generation int64, cursor, claimedReason string) projectRunFact {
	if lastError == "" {
		return plan
	}
	hash := projectPayloadHash("\x00task_error\x00" + lastError)
	if plan.version == "" {
		return projectRunFact{generation: generation, reason: "task_error", version: hash}
	}
	oldPlan, _, _ := strings.Cut(cursor, projectIdleErrorSeparator)
	version := plan.version + projectIdleErrorSeparator + hash
	// A retry must reconstruct exactly the original notification. For a
	// fresh observation, prefer the new plan and flag any concurrent error.
	if oldPlan == plan.version && (cursor != version || claimedReason == "task_error") {
		plan.reason, plan.summary = "task_error", ""
	} else {
		plan.summary += "，同时存在 task_error"
	}
	plan.version = version
	return plan
}

// Forget a cleared error or withdrawn readiness without notifying again
// about the unchanged half. A later recurrence can then be observed.
func projectIdleRemainder(cursor, version string) bool {
	plan, failure, both := strings.Cut(cursor, projectIdleErrorSeparator)
	return both && (version == plan || version == failure)
}

// ApplyObservation advances the cursor before posting. Retain the prior
// acknowledgement on this exact wait so a filtered item can give it back.
func projectIdleEvidence(r *taskWakeRow) string {
	if r.project == nil || r.ProjectGeneration == 0 || r.RunID != "" {
		return ""
	}
	raw, _ := json.Marshal(map[string]string{"prior_idle_cursor": r.cursor})
	return string(raw)
}

// Restore only omitted items, in the same transaction that consumes the
// validated projection. The wake and trigger keep the original version for
// receipt matching until settlement, including across a restart.
func restoreFilteredIdleCursors(ctx context.Context, tx *sql.Tx, request string, all, current []projectTaskEventPayloadEvent) error {
	if len(all) == len(current) {
		return nil
	}
	for _, e := range all {
		if e.ProjectGeneration == 0 || e.RunID != "" || slices.Contains(current, e) {
			continue
		}
		_, err := tx.ExecContext(ctx, `UPDATE project_waits SET cursor=json_extract(trigger_evidence_json,'$.prior_idle_cursor')
 WHERE trigger_change_version=? AND cursor=trigger_change_version AND json_valid(trigger_evidence_json)
 AND json_type(trigger_evidence_json,'$.prior_idle_cursor')='text' AND wait_id IN (
 SELECT wait_id FROM project_wait_wakeups WHERE claimed_by=? AND status='claimed'
 AND source_kind='task_change' AND source_id=? AND run_id='' AND change_version=? AND reason=?)`,
			e.Version, request, e.TaskID, e.Version, e.Reason)
		if err != nil {
			return err
		}
	}
	return nil
}
