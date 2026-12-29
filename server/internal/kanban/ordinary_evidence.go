package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// An ordinary user turn has no model decision. Project it from the committed
// receipt only, never from an editable, possibly cancelled queue item.
func ordinaryUserMessage(ctx context.Context, db queryRower, task string) (routerUserMessageRecord, bool, error) {
	var r routerUserMessageRecord
	present, err := projectExecTablePresent(ctx, db, "ordinary_launch_receipts")
	if err != nil || !present {
		return r, false, err
	}
	var body, when, raw string
	err = db.QueryRowContext(ctx, `SELECT a.message_id,a.body,t.created_at,a.payload_json
 FROM ordinary_launch_receipts a JOIN tasks t ON t.id=a.task_id AND t.root_id=a.root_id
 JOIN runflows r ON r.id=a.run_id AND r.task_id=t.id AND r.activity_id=a.message_id
 WHERE t.id=?`, task).Scan(&r.ID, &body, &when, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	p, err := decodeTaskMessagePayload(raw)
	if err != nil || !p.OrdinaryInitial || r.ID != "project-initial-"+task {
		return r, false, errors.New("ordinary instruction receipt mismatch")
	}
	r.Body, r.At, r.WorkflowChoice, r.WorkflowVersionID = body, parseRouterTime(when), p.WorkflowChoice, p.WorkflowVersionID
	return r, true, nil
}

// Never report an ordinary dispatch as an approved project action. Only a
// receipt created in the same transaction as this Run proves its origin.
func (s *Service) ordinaryCheckSource(ctx context.Context, state ProjectCutoverState, run *Runflow) (string, error) {
	if run.ID != routeLaunchRunID("ordinary:"+run.TaskID, 0) {
		return "", nil
	}
	r, ok, err := s.OrdinaryLaunchReceipt(ctx, state.Binding.RootID, run.TaskID)
	if err != nil {
		return "", err
	}
	var main ProjectContext
	if !ok || run.TriggeredBy != WorkflowTriggeredByUser || r.TaskID != state.Binding.TaskID || r.MessageID != "project-initial-"+run.TaskID ||
		r.RunID != run.ID || r.MessageID != run.ActivityID || r.GraphHash != run.GraphHash || r.Generation != state.Generation ||
		json.Unmarshal([]byte(r.BindingJSON), &main) != nil || !authoritativeMainContext(main, state.Binding.RootID) ||
		main.Ref != state.Binding.Ref || main.OwnerID != state.Binding.OwnerID {
		return "", errors.New("project check: ordinary launch identity or graph digest changed")
	}
	return r.MessageID, nil
}
