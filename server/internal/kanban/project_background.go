package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// The effect gate covers only a single background mutation and project user
// input admission. Never hold it during model inference, reads or waiting
// for user approval. Once an input is committed, older events cannot act.
func (s *TaskStore) dialogWriteGate(project string) projectTurnGate {
	g, _ := s.dialogWrites.LoadOrStore(project, make(projectTurnGate, 1))
	return g.(projectTurnGate)
}

func projectRuntimeLane(project, key string, background bool) string {
	lane := ProjectContextLaneKey(project, key)
	if background {
		return lane + "\x00events"
	}
	return lane
}

// RuntimeContextKey and RuntimeSessionKey select the private SDK transport.
// Tools, event receipts and approval decisions retain the original binding.
func (t *ProjectContextTurn) RuntimeContextKey() string {
	if t.background {
		return fmt.Sprintf("%s/events/%d", t.ContextKey, t.Ref.Revision)
	}
	return t.ContextKey
}

func (t *ProjectContextTurn) RuntimeSessionKey() string {
	if t.background {
		return RouterSessionKeyForProjectContext(t.ProjectID, t.RuntimeContextKey())
	}
	return t.SessionKey
}

func (rs *RouterService) closeEventRuntime(root, key string) {
	if agent := rs.agent(); agent != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := agent.CloseRouterSession(ctx, root, key); err != nil {
			log.Printf("[router] event runtime close: %v", err)
		}
	}
}

func (t *ProjectContextTurn) guardBackgroundWrites(tools []RouterToolSpec) []RouterToolSpec {
	if !t.background {
		return tools
	}
	out := append([]RouterToolSpec(nil), tools...)
	for i, s := range out {
		if s.Handler == nil || s.Class == RouterToolRead && s.Mutability == RouterToolReadOnly {
			continue
		}
		out[i].Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
			store := t.holder.taskStore()
			gate := store.dialogWriteGate(t.ProjectID)
			if err := gate.acquire(ctx, t.holder.closed); err != nil {
				return "", err
			}
			defer gate.release()
			if err := t.ValidateToolCall(ctx, s.Name); err != nil {
				return "", err
			}
			var args struct {
				TaskID string `json:"task_id"`
				Task   string `json:"task"`
			}
			// Resolve the same selector accepted by the underlying action tools.
			decodeErr := json.Unmarshal(raw, &args)
			if decodeErr == nil && args.TaskID == "" && args.Task != "" {
				args.TaskID, _ = resolveProjectSelector(ctx, store, t, args.Task)
			}
			// Narrow the guard only for a canonical, bound action target.
			if decodeErr != nil || t.projectTarget(ctx, args.TaskID) == nil {
				args.TaskID = ""
			}
			if err := t.checkEventInput(ctx, store, args.TaskID); err != nil {
				return "", err
			}
			return s.Handler(ctx, raw)
		}
	}
	return out
}

// Compare the latest non-revoked receipt for each source. A newer answer
// on another card cannot settle an unknown result on this one.
func (t *ProjectContextTurn) checkEventInput(ctx context.Context, store *TaskStore, taskID string) error {
	// A reconciliation is valid only against the same user input snapshot and
	// original task event for its entire lifetime.
	msg, err := scanProjectDialogMessage(store.db.QueryRowContext(ctx, projectDialogSelect+` WHERE id=?`, strings.TrimPrefix(t.TurnID, "dialog:")))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if request, ok := projectTaskEventRequestID(msg); ok && strings.HasPrefix(request, projectDeferredRequestPrefix) {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		row, err := loadProjectInboxRow(ctx, tx, request)
		if err != nil {
			return err
		}
		payload, err := parseProjectTaskEventPayload(row.payloadJSON)
		if err != nil {
			return err
		}
		valid, err := checkDeferredEvent(ctx, tx, projectDialogMainBinding(t), msg, request, payload.Events)
		if err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		if !valid || !t.liveProjectTargets && (taskID == "" || taskID != payload.Events[0].TaskID) {
			return fmt.Errorf("%w: reconciliation snapshot changed", ErrProjectContextAuthVersionStale)
		}
		return nil
	}
	var pending bool
	if t.liveProjectTargets {
		// Only new user input can supersede a live owner event. Generated
		// fallback proposals and unrelated foreground work are not stops.
		err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_dialog_messages m
          JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id
          WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=?
          AND m.origin=? AND m.source<>'pilot' AND m.seq>? AND i.session_key=? AND i.binding_version=?
          AND i.state<>'revoked' AND (?='' OR m.timeline<>'task-instruction' OR m.source='task:'||?))`,
			t.RootID, t.ProjectID, t.ContextKey, t.OwnerID, ProjectDialogOriginUser, max(msg.Sequence, t.userSequence), t.SessionKey, t.Ref.Revision, taskID, taskID).Scan(&pending)
		if err != nil || !pending {
			return err
		}
		return t.deferEventWrite(ctx, store)
	}
	err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM (
 SELECT m.seq,i.state,ROW_NUMBER() OVER(PARTITION BY m.source,m.timeline ORDER BY m.seq DESC) AS ord
 FROM project_dialog_messages m JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id
 WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=? AND m.origin=?
 AND i.root_id=m.root_id AND i.project_id=m.project_id AND i.session_key=? AND i.binding_version=? AND i.task_id='' AND i.state<>'revoked'
 AND (?='' OR m.timeline<>'task-instruction' OR m.source='task:'||?)
 ) WHERE seq>? OR state='received' OR (ord=1 AND state<>'processed'))`, t.RootID, t.ProjectID, t.ContextKey, t.OwnerID, ProjectDialogOriginUser, t.SessionKey, t.Ref.Revision, taskID, taskID, t.userSequence).Scan(&pending)
	if err != nil {
		return err
	}
	if !pending && t.holder.service.workspaceTurn(projectDialogMainBinding(t)) == nil {
		return nil
	}
	return t.deferEventWrite(ctx, store)
}

// Both the SDK binding and the handler validate the version. A rejection at
// either boundary must leave a reference for the next turn.
func (t *ProjectContextTurn) deferEventWrite(ctx context.Context, store *TaskStore) error {
	if _, err := store.db.ExecContext(ctx, `UPDATE project_dialog_messages SET state='deferred_by_input'
 WHERE root_id=? AND project_id=? AND context_key=? AND owner_id=? AND origin=? AND id=? AND client_message_id NOT LIKE ?`,
		t.RootID, t.ProjectID, t.ContextKey, t.OwnerID, ProjectDialogOriginEvent, strings.TrimPrefix(t.TurnID, "dialog:"), projectTaskEventClientPrefix+projectDeferredRequestPrefix+"%"); err != nil {
		return err
	}
	return fmt.Errorf("%w: user input has priority; inspect current decisions before continuing", ErrProjectContextAuthVersionStale)
}

// A deferred action is a prompt to reconcile receipts, never an instruction
// to reissue anything. Never include the old action or Worker instructions.
func projectDeferredEvents(ctx context.Context, store *TaskStore, b ProjectContext, msg ProjectDialogMessage) ([]RouterPromptBackground, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT m.id,m.seq,m.source,m.timeline,i.payload_json FROM project_dialog_messages m
 JOIN project_inbox_messages i ON i.turn_id='dialog:'||m.id AND i.root_id=m.root_id AND i.project_id=m.project_id
 WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=? AND m.origin=? AND m.state='deferred_by_input'
 AND m.id<>? AND i.session_key=? AND i.binding_version=? AND i.task_id='' AND i.state IN ('consumed','processed')
 ORDER BY m.seq DESC LIMIT 4`, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginEvent, msg.ID, b.SessionKey, b.Revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RouterPromptBackground
	for rows.Next() {
		var bg RouterPromptBackground
		var raw string
		if err := rows.Scan(&bg.Ref, &bg.Order, &bg.Source, &bg.Timeline, &raw); err != nil {
			return nil, err
		}
		bg.Origin = ProjectDialogOriginSourceBackground
		bg.Body = "用户插话时后台写入已暂缓。根据最新要求核对 project_tasks(progress=true) 和原操作回执，切勿直接重发。"
		if p, err := parseProjectTaskEventPayload(raw); err == nil {
			for _, ev := range p.Events[:min(len(p.Events), 8)] {
				if projectHintID(ev.TaskID) {
					bg.Body += " task_id=" + ev.TaskID
				}
			}
		}
		bg.Ref = "deferred:" + bg.Ref
		out = append(out, bg)
	}
	return out, rows.Err()
}
