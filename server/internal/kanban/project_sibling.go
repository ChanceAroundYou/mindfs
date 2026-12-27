package kanban

import (
	"context"
	"encoding/json"
	"mindfs/server/internal/controlsync/projectref"
	"sync"
)

// Only immutable, individually approved local task actions may coexist
// with a read grant. Plan, permission, ownership and unknown decisions remain
// version barriers. This does not change the scope, expiry or generation.
func (o *ProjectOwnership) OnlyApprovedTaskActions(ctx context.Context, ref projectref.ProjectRef, owner, exceptTask string, from, to int64) bool {
	if from < 0 || to <= from || o == nil || o.store == nil {
		return false
	}
	rows, err := o.store.db.QueryContext(ctx, `SELECT d.version,d.request_id,d.decision_id,d.payload_json,a.task_id,a.action_precondition_json,d.kind,a.action_kind
 FROM project_decisions d
 JOIN project_action_snapshots s ON s.decision_id=d.decision_id AND s.payload_json=d.payload_json
 JOIN pending_asks a ON a.decision_id=s.request_id
 WHERE d.project_id=? AND d.version>? AND d.version<=?
 AND a.kind='approval' AND a.root_id=? AND a.task_id<>?
 AND (a.decided_by=? OR (a.decided_by=? AND a.decision_note=? AND a.caller_role='router')) AND a.user_id=a.decided_user_id AND a.user_id<>''
 AND a.status IN ('executing','executed','execution_unknown') ORDER BY d.version`,
		ref.ProjectID, from, to, ref.RootID, exceptTask, PendingAskActorUser, PendingAskActorController, projectOwnerDecision)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var req, id, raw, task, pre, kind, approval string
		var version int64
		if rows.Scan(&version, &req, &id, &raw, &task, &pre, &kind, &approval) != nil || version != from+1 || req != id+":decision" {
			return false
		}
		var pins map[string]any
		if json.Unmarshal([]byte(pre), &pins) != nil || pins["snapshot_hash"] != projectPayloadHash(raw) {
			return false
		}
		if kind == projectActionDecisionKind {
			payload, err := decodeProjectActionPayload(raw)
			if err != nil || approval != PendingAskActionProjectStartWorkflow || payload.Ref != ref || payload.OwnerID != owner || payload.TaskID != task || payload.ContextKey != ProjectMainContextKey || pins["graph_digest"] != payload.GraphDigest {
				return false
			}
		} else {
			var proposal projectCloseoutProposal
			if json.Unmarshal([]byte(raw), &proposal) != nil || !isCloseoutScope(proposal.Kind) || approval != "project."+proposal.Kind || kind != "project_"+proposal.Kind || proposal.Ref != ref || proposal.Owner != owner || proposal.Args.TaskID != task || proposal.Decision != id || pins["graph_digest"] != projectPayloadHash(raw) {
				return false
			}
		}
		from = version
	}
	return rows.Err() == nil && from == to
}

// Serialize only the local approval commit and submission. Model turns and
// workflow execution remain independent once a Run receipt has been recorded.
var projectApprovalLocks [64]sync.Mutex

func lockProjectApproval(root string) func() {
	var bucket byte
	for i := range len(root) {
		bucket = bucket*31 + root[i]
	}
	m := &projectApprovalLocks[int(bucket)%len(projectApprovalLocks)]
	m.Lock()
	return m.Unlock
}

func (r *projectActionResume) setLaunchVersion(version int64) error {
	r.req.ExpectedVersion = version
	action, _, err := normalizeProjectActionSubmitRequest(r.req)
	if err != nil {
		return err
	}
	if r.action.ActionID != action.ActionID {
		return ErrProjectActionSubmitConflict
	}
	r.action = action
	return nil
}
