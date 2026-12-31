package mindfs

import (
	"context"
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

// A standalone task_error already in the inbox remains an exceptional event
// during archive or cutover drain. It needs the original turn receipt, even
// though no new observation or action is allowed. Never extend that exception
// to a plan (including a combined notice whose primary reason is task_error).
func projectWakeVisible(ctx context.Context, q messageQueueExecer, root, actor, request string, ev projectTaskEventPayloadEvent) (bool, error) {
	fact, err := projectTaskWakeFact(ctx, q, root, ev.TaskID, ev.RunID, ev.ProjectGeneration, actor, ev.Version, ev.Reason)
	if err != nil || ev.Version == "" || fact.actor != "" && fact.actor != actor {
		return false, err
	}
	if fact.generation == ev.ProjectGeneration && fact.version == ev.Version && fact.reason == ev.Reason && fact.attempt == ev.Attempt {
		return true, nil
	}
	if request == "" || ev.RunID != "" || ev.Reason != "task_error" || strings.Contains(ev.Version, projectIdleErrorSeparator) || ev.Summary != "" {
		return false, nil
	}
	var draining bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t
 JOIN project_task_routes r ON r.root_id=t.root_id AND r.task_id=t.id AND r.owner_side='project'
 JOIN project_wait_wakeups w ON w.root_id=t.root_id AND w.project_id=r.project_id AND w.source_id=t.id
 WHERE t.root_id=? AND t.id=? AND t.task_number=? AND w.source_kind='task_change' AND w.run_id=''
 AND w.reason='task_error' AND w.change_version=? AND w.status='claimed' AND w.claimed_by=?
 AND ((r.phase='active' AND r.generation=? AND t.archived_at<>'') OR (r.phase='frozen' AND r.generation=?)))`,
		root, ev.TaskID, ev.Number, ev.Version, request, ev.ProjectGeneration, ev.ProjectGeneration+1).Scan(&draining)
	return draining, err
}
