package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// A failed reply can follow a successful owner repair. Reconcile only the
// exact effects of this turn; an unrelated task update is never a receipt.
func verifiedDialogRepair(ctx context.Context, tx *sql.Tx, c ProjectContext, msg ProjectDialogMessage) (string, error) {
	if !workspaceTaskRequest(msg) || c.ContextKey != ProjectMainContextKey {
		return "", nil
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='project_action_snapshots')`).Scan(&exists); err != nil || !exists {
		return "", err
	}
	prefix := projectDialogInboxRequestID(msg.ID) + ":closeout:"
	rows, err := tx.QueryContext(ctx, `SELECT request_id,decision_id,expected_version,payload_json FROM project_action_snapshots
 WHERE substr(decision_id,1,?)=? ORDER BY decision_id`, len(prefix), prefix)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var receipts []string
	for rows.Next() {
		var request string
		var snap projectActionSnapshot
		if err := rows.Scan(&request, &snap.DecisionID, &snap.ExpectedVersion, &snap.Payload); err != nil {
			return "", err
		}
		var p projectCloseoutProposal
		if json.Unmarshal([]byte(snap.Payload), &p) != nil || p.Args.ActionSeq == nil || *p.Args.ActionSeq < 0 ||
			p.Decision != prefix+strconv.Itoa(*p.Args.ActionSeq) || p.Decision != snap.DecisionID || p.Version != snap.ExpectedVersion ||
			p.Ref != c.Ref || p.Owner != c.OwnerID || p.Args.TaskID == "" || p.Args.RunID == "" ||
			(p.Kind != "request_repair" && p.Kind != "record_acceptance") || request != ProjectActionIntentRequestID(p.actionID()) {
			return "", nil
		}
		ok, err := verifiedDialogEffect(ctx, tx, c, snap, p, request)
		if err != nil || !ok {
			return "", err
		}
		if p.Kind == "request_repair" {
			receipts = append(receipts, fmt.Sprintf("任务 %s，Run %s，动作 %s", p.Args.TaskID, p.Args.RunID, p.actionID()))
		}
	}
	if err := rows.Err(); err != nil || len(receipts) == 0 {
		return "", err
	}
	return "上轮回复中断。已核实原卡返修已提交，未重复派发。执行结果与验收仍待核对。\n\n" + strings.Join(receipts, "\n"), nil
}

func verifiedDialogEffect(ctx context.Context, tx *sql.Tx, c ProjectContext, snap projectActionSnapshot, p projectCloseoutProposal, request string) (bool, error) {
	id, task := p.actionID(), p.Args.TaskID
	a, err := scanPendingAsk(tx.QueryRowContext(ctx, "SELECT "+pendingAskColumns+" FROM pending_asks WHERE decision_id=?", request))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if a.Status != PendingAskStatusExecuted || !ProjectDecisionActorValid(a) || a.ActionKind != "project."+p.Kind ||
		a.RootID != c.RootID || a.TaskID != task || a.ActionPayload["action_id"] != id || a.ActionPrecondition["snapshot_hash"] != projectPayloadHash(snap.Payload) ||
		a.ExecutionResult["action_id"] != id || a.ExecutionResult["processed"] != true || a.ExecutionResult["run_id"] != p.Args.RunID {
		return false, nil
	}
	rec, found, err := loadCutoverRecordTx(ctx, tx, c.RootID, task)
	if err != nil || !found {
		return false, err
	}
	if rec.binding.Ref != c.Ref || rec.binding.OwnerID != c.OwnerID || rec.binding.TaskID != task || rec.owner != ProjectCutoverSideProject || rec.phase != ProjectCutoverPhaseActive || rec.generation != p.Generation {
		return false, nil
	}
	if _, err := verifyCutoverTaskBindingTx(ctx, tx, c.RootID, task, rec.binding); err != nil {
		return false, err
	}
	claim, found, err := loadCutoverClaimTx(ctx, tx, c.RootID, task, id)
	if err != nil || !found {
		return false, err
	}
	if !sameCutoverClaimIdentity(claim, ProjectCutoverSideProject, p.Generation, projectCutoverBindingDigest(rec.binding)) ||
		claim.BindingRevision != c.Revision || claim.State != ProjectCutoverClaimResolved || claim.RunID != p.Args.RunID || claim.EvidenceJSON != snap.Payload {
		return false, nil
	}
	effect := (&projectActionResume{snap: snap, ask: a}).effect(p).event()
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_authorized_actions a
 JOIN task_execution_engines te ON te.task_id=? AND te.engine='workflow' AND te.runflow_id=?
 JOIN runflows f ON f.id=te.runflow_id AND f.task_id=te.task_id
 JOIN project_decisions d ON d.project_id=a.project_id AND d.decision_id=? AND d.kind=? AND d.payload_json=?
 JOIN task_events e ON e.id=? AND e.task_id=? AND e.type=? AND e.payload_json=?
 WHERE a.project_id=? AND a.node_id=? AND a.root_id=? AND a.root_instance=? AND a.revision=? AND a.action_id=? AND a.scope=?
 AND NOT EXISTS(SELECT 1 FROM project_stops s WHERE s.project_id=a.project_id AND s.node_id=a.node_id AND s.root_id=a.root_id AND s.action_id=a.action_id AND s.state='confirmed'))`,
		task, p.Args.RunID, p.Decision, "project_"+p.Kind, snap.Payload, effect.ID, task, effect.Type, effect.Payload, c.ProjectID, c.NodeID, c.RootID, c.RootInstance, c.Revision, id, p.Kind).Scan(&valid)
	return valid, err
}
