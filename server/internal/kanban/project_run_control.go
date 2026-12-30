package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type projectRunControl struct {
	Mode     string              `json:"mode"`
	Reason   string              `json:"reason"`
	Revision int                 `json:"revision"`
	Graph    *WorkflowDefinition `json:"graph,omitempty"`
	AskID    string              `json:"ask_id,omitempty"`
	Answers  map[string]string   `json:"answers,omitempty"`
}

func projectRunControlSchema() map[string]any {
	return objectSchema(map[string]any{
		"mode":     map[string]any{"type": "string", "enum": []string{"pause", "resume", "edit", "answer"}},
		"revision": map[string]any{"type": "integer", "minimum": 0},
		"reason":   map[string]any{"type": "string"},
		"ask_id":   map[string]any{"type": "string"},
		"answers":  map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
		"graph":    map[string]any{"type": "object"},
	}, []string{"mode", "revision", "reason"})
}
func projectRunControlStamp(ctx context.Context, store *TaskStore, task Task, run *Runflow, c *projectRunControl, user string) (string, error) {
	if c == nil || c.Revision != run.Revision || strings.TrimSpace(c.Reason) == "" || len(c.Reason) > 1500 || c.Mode != "edit" && c.Graph != nil || c.Mode != "answer" && (c.AskID != "" || c.Answers != nil) {
		return "", ErrProjectActionSubmitInvalid
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return "", err
	}
	state := []any{task.ID, task.Status, run.ID, run.Revision, run.GraphHash}
	for _, row := range rows {
		state = append(state, []any{row.ID, row.ExecutionGen, row.BindingVersion, row.Status, row.PendingReason, row.SessionKey})
	}
	switch c.Mode {
	case "pause":
		if task.Status != StatusRunning {
			return "", ErrRunflowNodeNotActionable
		}
	case "resume":
		var last string
		err := store.db.QueryRowContext(ctx, `SELECT type FROM task_events WHERE task_id=? AND type IN ('task_paused','resumed','task_failed','cancelled','completed','reopened') ORDER BY rowid DESC LIMIT 1`, task.ID).Scan(&last)
		if err != nil || task.Status != StatusPending || last != "task_paused" {
			return "", ErrRunflowNodeNotActionable
		}
	case "answer":
		ask, err := NewPendingAskStore(store.db).GetPendingAsk(ctx, c.AskID)
		if err != nil || ask.Source != PendingAskSourceNode || ask.Kind != PendingAskKindQuestion || ask.Status != PendingAskStatusPending || ask.RootID != task.RootID || ask.TaskID != task.ID || ask.RunflowID != run.ID || ask.SessionKey == "" || len(c.Answers) == 0 {
			return "", ErrPendingAskUnauthorized
		}
		row, ok := workflowLatestTopLevelRunflowNodes(rows)[ask.NodeID]
		if !ok || user == "" || ask.UserID != "" && ask.UserID != user || !projectWorkerAskMatches(ask, row) {
			return "", ErrPendingAskUnauthorized
		}
		if projectWorkerQuestionRequiresUser(ask) || ask.ExpiresAt != nil && !NewPendingAskStore(store.db).clock().Before(*ask.ExpiresAt) {
			return "", ErrPendingAskUnauthorized
		}
		if _, err := PendingAskAnswerFromLiveAnswers(ask, c.Answers); err != nil {
			return "", err
		}
		state = append(state, ask.Questions, ask.ToolCallID, ask.NodeID, ask.UserID, row.ID, row.ExecutionGen, row.BindingVersion, row.SessionKey)
	case "edit":
		if c.Graph == nil {
			return "", ErrProjectActionSubmitInvalid
		}
		if err := ValidateWorkflowDefinitionForAuthoring(*c.Graph); err != nil {
			return "", err
		}
		if projectGraphWritesWorkspace(*c.Graph) && !projectGraphWritesWorkspace(run.Graph) {
			return "", errors.New("cannot add write scope to a read-only Run")
		}
		if err := validateRunflowEdit(run, *c.Graph, rows); err != nil {
			return "", err
		}
		changed := editedRunflowNodeIDs(run.Graph, *c.Graph)
		for _, row := range rows {
			if changed[row.NodeID] && (row.Status == RunflowNodeRunning || row.Status == RunflowNodeSuccess) {
				return "", ErrRunflowNodeNotActionable
			}
		}
		for _, prev := range run.Graph.Nodes {
			if _, ok := c.Graph.node(prev.ID); !ok {
				return "", errors.New("removing existing nodes is not supported")
			}
		}
	default:
		return "", ErrProjectActionSubmitInvalid
	}
	raw, err := json.Marshal(state)
	return projectPayloadHash(string(raw)), err
}
func (r *projectActionResume) applyRunControl(ctx context.Context, p projectCloseoutProposal, task Task, run *Runflow) error {
	c := p.Args.Control
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch c.Mode {
	case "pause":
		return r.svc.PauseRunflow(ctx, task.RootID, task.ID, c.Reason)
	case "resume":
		_, err := r.svc.Resume(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: c.Reason})
		return err
	case "answer":
		act, err := r.svc.ActivityServiceForRoot(task.RootID)
		if err != nil {
			return err
		}
		return act.applyRouteAnswerAsk(ctx, &RouterDecision{ID: p.actionID(), TaskID: task.ID, RootID: task.RootID}, task, nil, nil, RouterAction{Seq: *p.Args.ActionSeq, AskID: c.AskID, Answers: c.Answers, Reason: c.Reason, Kind: RouterActionAnswerWaiting})
	case "edit":
		next, err := r.svc.EditRunflowGraph(ctx, task.RootID, task.ID, c.Revision, *c.Graph)
		if err != nil {
			return err
		}
		if next != c.Revision+1 {
			return fmt.Errorf("%w: unexpected new revision", ErrProjectActionSubmitUnknown)
		}
		return nil
	}
	return ErrProjectActionSubmitInvalid
}
