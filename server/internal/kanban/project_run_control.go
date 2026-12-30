package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type projectRunProfile struct {
	Agent  *string `json:"agent,omitempty"`
	Model  *string `json:"model,omitempty"`
	Effort *string `json:"effort,omitempty"`
}

type projectRunControl struct {
	NodeID   string              `json:"node_id,omitempty"`
	Profile  *projectRunProfile  `json:"profile,omitempty"`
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
		"node_id":  map[string]any{"type": "string"},
		"profile":  objectSchema(map[string]any{"agent": map[string]any{"type": "string"}, "model": map[string]any{"type": "string"}, "effort": map[string]any{"type": "string"}}, nil),
	}, []string{"mode", "revision", "reason"})
}

var errProjectProfileUnchanged = errors.New("project run profile unchanged")

func projectRunControlStamp(ctx context.Context, store *TaskStore, task Task, run *Runflow, c *projectRunControl, user string) (string, error) {
	if c != nil && c.Revision != run.Revision {
		return "", fmt.Errorf("%w: current revision %d, refresh project_tasks", ErrProjectActionSubmitInvalid, run.Revision)
	}
	if c == nil || strings.TrimSpace(c.Reason) == "" || len(c.Reason) > 1500 || c.Mode != "edit" && (c.Graph != nil || c.Profile != nil || c.NodeID != "") || c.Mode != "answer" && (c.AskID != "" || c.Answers != nil) {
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
		graph, err := projectRunControlGraph(run, c)
		if err != nil {
			return "", err
		}
		if c.Profile != nil {
			before, _ := run.Graph.node(c.NodeID)
			after, _ := graph.node(c.NodeID)
			if run.Graph.AgentProfileFor(before) == graph.AgentProfileFor(after) {
				return "", errProjectProfileUnchanged
			}
		}
		if err := projectValidateRunEdit(run, graph, rows); err != nil {
			return "", err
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
		ctx = context.WithValue(context.WithValue(ctx, projectEffectKey{}, struct{}{}), projectTransitionKey{}, projectTransition{effect: r.effect(p), event: "task_paused"})
		return r.svc.PauseRunflow(ctx, task.RootID, task.ID, c.Reason)
	case "resume":
		ctx = context.WithValue(context.WithValue(ctx, projectEffectKey{}, struct{}{}), projectTransitionKey{}, projectTransition{effect: r.effect(p), event: "resumed"})
		_, err := r.svc.Resume(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: c.Reason})
		return err
	case "answer":
		act, err := r.svc.ActivityServiceForRoot(task.RootID)
		if err != nil {
			return err
		}
		return act.applyRouteAnswerAsk(ctx, &RouterDecision{ID: p.actionID(), TaskID: task.ID, RootID: task.RootID}, task, nil, nil, RouterAction{Seq: *p.Args.ActionSeq, AskID: c.AskID, Answers: c.Answers, Reason: c.Reason, Kind: RouterActionAnswerWaiting})
	case "edit":
		graph, err := projectRunControlGraph(run, c)
		if err != nil {
			return err
		}
		store, _, err := r.svc.loadForMove(ctx, task.RootID, task.ID)
		if err != nil {
			return err
		}
		if projectGraphConfigOnly(run.Graph, graph) {
			return projectSaveRunConfig(ctx, store, run, graph)
		}
		ctx = context.WithValue(ctx, projectRunEditKey{}, run.ID)
		next, err := r.svc.EditRunflowGraph(ctx, task.RootID, task.ID, c.Revision, graph)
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

func projectRunControlGraph(run *Runflow, c *projectRunControl) (WorkflowDefinition, error) {
	if run == nil || c == nil || c.Mode != "edit" {
		return WorkflowDefinition{}, ErrProjectActionSubmitInvalid
	}
	if c.Graph != nil {
		if c.Profile != nil || c.NodeID != "" {
			return WorkflowDefinition{}, ErrProjectActionSubmitInvalid
		}
		return cloneGraph(*c.Graph), nil
	}
	if c.Profile == nil || strings.TrimSpace(c.NodeID) == "" {
		return WorkflowDefinition{}, ErrProjectActionSubmitInvalid
	}
	graph := cloneGraph(run.Graph)
	if _, err := requireAgentNode(run, c.NodeID); err != nil {
		return WorkflowDefinition{}, err
	}
	fields := []struct {
		key   string
		value *string
		max   int
	}{{"agent", c.Profile.Agent, 64}, {"model", c.Profile.Model, 128}, {"effort", c.Profile.Effort, 64}}
	changed := false
	for _, f := range fields {
		if f.value != nil {
			v := strings.TrimSpace(*f.value)
			if v == "" || len(v) > f.max {
				return WorkflowDefinition{}, ErrProjectActionSubmitInvalid
			}
			setGraphNodeParam(&graph, c.NodeID, f.key, v)
			changed = true
		}
	}
	if !changed {
		return WorkflowDefinition{}, ErrProjectActionSubmitInvalid
	}
	return graph, nil
}

func projectGraphConfigOnly(old, next WorkflowDefinition) bool {
	copy := cloneGraph(next)
	if len(old.Nodes) != len(next.Nodes) {
		return false
	}
	for i, n := range next.Nodes {
		if old.Nodes[i].ID != n.ID || n.Kind != NodeKindAgent && !workflowNodeParamsEquivalent(old.Nodes[i], n) || !configOnlyChangeFields(old.Nodes[i], n) {
			return false
		}
		copy.Nodes[i] = cloneWorkflowNode(old.Nodes[i])
	}
	return runflowJSONEqual(old, copy)
}

func projectValidateRunEdit(run *Runflow, graph WorkflowDefinition, rows []RunflowNode) error {
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return err
	}
	if projectGraphWritesWorkspace(graph) && !projectGraphWritesWorkspace(run.Graph) {
		return errors.New("cannot add write scope to a read-only Run")
	}
	if err := validateRunflowEdit(run, graph, rows); err != nil {
		return err
	}
	if runflowJSONEqual(run.Graph, graph) {
		return fmt.Errorf("%w: unchanged workflow", ErrProjectActionSubmitInvalid)
	}
	changed := editedRunflowNodeIDs(run.Graph, graph)
	config := projectGraphConfigOnly(run.Graph, graph)
	for _, node := range graph.Nodes {
		if !changed[node.ID] || node.Kind != NodeKindAgent {
			continue
		}
		desired, err := ResolveNodeAgentProfile(graph.AgentProfileFor(node))
		if err != nil {
			return err
		}
		actual, basis, err := ResolveWorkflowNodeConnector(desired, node)
		if err != nil {
			return err
		}
		if err = validateWorkflowNodeModel(actual, basis, node.ID); err != nil {
			return err
		}
		if prev, ok := run.Graph.node(node.ID); ok {
			before := run.Graph.AgentProfileFor(prev)
			after := graph.AgentProfileFor(node)
			selectionChanged := before.Model != after.Model || before.Agent != after.Agent
			if !config && (selectionChanged || before.Effort != after.Effort) {
				return fmt.Errorf("%w: edit execution settings separately from graph structure", ErrProjectActionSubmitInvalid)
			}
			if selectionChanged && (actual.Agent != desired.Agent || actual.Model != desired.Model) {
				return fmt.Errorf("%w: selected model does not meet node %s requirements", ErrRunflowNodeNotActionable, node.ID)
			}
		}
	}
	for _, row := range rows {
		if changed[row.NodeID] && (row.Status == RunflowNodeSuccess || !config && (row.Status == RunflowNodeRunning || row.PendingReason != "")) {
			return ErrRunflowNodeNotActionable
		}
	}
	for _, prev := range run.Graph.Nodes {
		if _, ok := graph.node(prev.ID); !ok {
			return errors.New("removing existing nodes is not supported")
		}
	}
	return nil
}
