package kanban

// 执行档选择（agent/model/effort/fast/mode）随留言落库，并经内置单节点
// Workflow 作为运行参数写进 Runflow 快照——直连回合已迁移（Task 8）。

import (
	"context"
	"encoding/json"
	"testing"
)

func nodeParamsOfRun(t *testing.T, tasks *TaskStore, taskID string) map[string]any {
	t.Helper()
	run, err := tasks.WorkflowRunForTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}
	if run.WorkflowID != WorkflowBuiltInID {
		t.Fatalf("run workflow_id = %q, want %q", run.WorkflowID, WorkflowBuiltInID)
	}
	if len(run.Graph.Nodes) != 1 {
		t.Fatalf("built-in graph nodes = %d, want 1", len(run.Graph.Nodes))
	}
	return run.Graph.Nodes[0].Params
}

func TestActivityService_SelectedExecution_AgentOverrideStoredAndPassed(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	userAct, _, err := f.service.startSelectedExecution(ctx, "task-1", "换个 agent", CommentWorkflowChoiceDisabled, nil, TurnSelection{Agent: "codex"})
	if err != nil {
		t.Fatalf("CreateUserActivityWithAgent: %v", err)
	}
	exec.waitExecuted(t)
	params := nodeParamsOfRun(t, f.tasks, "task-1")
	if got, _ := params["agent"].(string); got != "codex" {
		t.Fatalf("runflow node agent = %q, want codex", got)
	}
	if got, _ := params["prompt"].(string); got != "换个 agent" {
		t.Fatalf("runflow node prompt = %q, want the user message", got)
	}

	storedUser, err := f.service.activities.Get(ctx, userAct.ID)
	if err != nil {
		t.Fatalf("Get user: %v", err)
	}
	var payload struct {
		Agent string `json:"agent"`
	}
	if err := json.Unmarshal([]byte(storedUser.PayloadJSON), &payload); err != nil {
		t.Fatalf("payload json: %v (%q)", err, storedUser.PayloadJSON)
	}
	if payload.Agent != "codex" {
		t.Fatalf("payload agent = %q, want codex", payload.Agent)
	}
}

func TestActivityService_SelectedExecution_ModelOverrideStoredAndPassed(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	userAct, _, err := f.service.startSelectedExecution(ctx, "task-1", "换个模型", CommentWorkflowChoiceDisabled, nil, TurnSelection{Agent: "codex", Model: "sonnet"})
	if err != nil {
		t.Fatalf("CreateUserActivityWithSelection: %v", err)
	}
	exec.waitExecuted(t)
	params := nodeParamsOfRun(t, f.tasks, "task-1")
	if got, _ := params["agent"].(string); got != "codex" {
		t.Fatalf("runflow node agent = %q, want codex", got)
	}
	if got, _ := params["model"].(string); got != "sonnet" {
		t.Fatalf("runflow node model = %q, want sonnet", got)
	}

	storedUser, err := f.service.activities.Get(ctx, userAct.ID)
	if err != nil {
		t.Fatalf("Get user: %v", err)
	}
	var payload struct {
		Agent string `json:"agent"`
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(storedUser.PayloadJSON), &payload); err != nil {
		t.Fatalf("payload json: %v (%q)", err, storedUser.PayloadJSON)
	}
	if payload.Agent != "codex" || payload.Model != "sonnet" {
		t.Fatalf("payload = %#v, want agent=codex model=sonnet", payload)
	}
}

func TestActivityService_SelectedExecution_EffortFastModeStoredAndPassed(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	userAct, _, err := f.service.startSelectedExecution(ctx, "task-1", "换个档位", CommentWorkflowChoiceDisabled, nil, TurnSelection{
		Agent:       "codex",
		Model:       "sonnet[1m]",
		Effort:      "high",
		FastService: "on",
		Mode:        "acceptEdits",
	})
	if err != nil {
		t.Fatalf("CreateUserActivityWithSelection: %v", err)
	}
	exec.waitExecuted(t)
	params := nodeParamsOfRun(t, f.tasks, "task-1")
	if got, _ := params["effort"].(string); got != "high" {
		t.Fatalf("runflow node effort = %q, want high", got)
	}
	if got, _ := params["fast_service"].(string); got != "on" {
		t.Fatalf("runflow node fast_service = %q, want on", got)
	}
	if got, _ := params["mode"].(string); got != "acceptEdits" {
		t.Fatalf("runflow node mode = %q, want acceptEdits", got)
	}

	storedUser, err := f.service.activities.Get(ctx, userAct.ID)
	if err != nil {
		t.Fatalf("Get user: %v", err)
	}
	var payload struct {
		Model       string `json:"model"`
		Effort      string `json:"effort"`
		FastService string `json:"fast_service"`
		Mode        string `json:"mode"`
	}
	if err := json.Unmarshal([]byte(storedUser.PayloadJSON), &payload); err != nil {
		t.Fatalf("payload json: %v (%q)", err, storedUser.PayloadJSON)
	}
	if payload.Model != "sonnet[1m]" || payload.Effort != "high" || payload.FastService != "on" || payload.Mode != "acceptEdits" {
		t.Fatalf("payload = %#v, want all explicit tiers stored", payload)
	}
}

func TestActivityService_DispatchLegacyDirect_UsesStoredModelOverride(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	userAct := &TaskActivity{
		ID:             "act-user-model",
		TaskID:         "task-1",
		RootID:         f.root.ID,
		Type:           ActivityTypeUserMessage,
		Body:           "用 sonnet 跑",
		Status:         ActivityStatusPending,
		PayloadJSON:    `{"agent":"codex","model":"sonnet"}`,
		WorkflowChoice: CommentWorkflowChoiceDisabled,
		Author:         "user",
		Role:           RoleUser,
	}
	if err := f.service.activities.Insert(ctx, userAct); err != nil {
		t.Fatalf("Insert user: %v", err)
	}

	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	agentAct, err := f.service.dispatchLegacyActivity(ctx, Task{ID: "task-1", RootID: f.root.ID}, userAct, nil, nil)
	if err != nil {
		t.Fatalf("dispatchLegacyActivity: %v", err)
	}
	exec.waitExecuted(t)
	params := nodeParamsOfRun(t, f.tasks, "task-1")
	if got, _ := params["agent"].(string); got != "codex" {
		t.Fatalf("dispatch should restore the stored agent choice, got %q", got)
	}
	if got, _ := params["model"].(string); got != "sonnet" {
		t.Fatalf("dispatch should restore the stored model choice, got %q", got)
	}
	if agentAct.RunID == "" {
		t.Fatal("agent activity must be linked to the built-in runflow")
	}
}

func TestActivityService_SelectedExecution_NoAgentOverrideKeepsLegacyPath(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	userAct, _, err := f.service.startSelectedExecution(ctx, "task-1", "普通留言", CommentWorkflowChoiceDisabled, nil, TurnSelection{})
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	exec.waitExecuted(t)
	params := nodeParamsOfRun(t, f.tasks, "task-1")
	if _, ok := params["agent"]; ok {
		t.Fatalf("legacy path should not add an agent override, got %v", params["agent"])
	}
	if got, _ := params["prompt"].(string); got != "普通留言" {
		t.Fatalf("runflow node prompt = %q, want the user message", got)
	}
	storedUser, err := f.service.activities.Get(ctx, userAct.ID)
	if err != nil {
		t.Fatalf("Get user: %v", err)
	}
	if storedUser.PayloadJSON != "" {
		t.Fatalf("payload_json = %q, want empty when no agent override", storedUser.PayloadJSON)
	}
}

func TestActivityService_DispatchLegacyDirect_UsesStoredAgentOverride(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	// 模拟一条已经落库、带 agent 选择的留言与其占位回复：dispatch 必须从留言
	// payload 里恢复这个选择，写进内置 Runflow 的运行参数（Router 改道同理）。
	userAct := &TaskActivity{
		ID:             "act-user-agent",
		TaskID:         "task-1",
		RootID:         f.root.ID,
		Type:           ActivityTypeUserComment,
		Body:           "用 codex 跑",
		Status:         ActivityStatusPending,
		PayloadJSON:    `{"agent":"codex"}`,
		WorkflowChoice: CommentWorkflowChoiceDisabled,
		Author:         "user",
		Role:           RoleUser,
	}
	if err := f.service.activities.Insert(ctx, userAct); err != nil {
		t.Fatalf("Insert user: %v", err)
	}
	agentAct := &TaskActivity{
		ID:        "act-agent-agent",
		TaskID:    "task-1",
		RootID:    f.root.ID,
		Type:      ActivityTypeAgentReply,
		Status:    ActivityStatusPending,
		ReplyToID: userAct.ID,
		Author:    "agent",
		Role:      RoleAgent,
	}
	if err := f.service.activities.Insert(ctx, agentAct); err != nil {
		t.Fatalf("Insert agent: %v", err)
	}

	exec := &recordingWorkflowExecutor{done: make(chan struct{})}
	f.service.SetWorkflowExecutor(exec)

	if _, err := f.service.dispatchLegacyActivity(ctx, Task{ID: "task-1", RootID: f.root.ID}, userAct, nil, agentAct); err != nil {
		t.Fatalf("dispatchLegacyActivity: %v", err)
	}
	exec.waitExecuted(t)
	params := nodeParamsOfRun(t, f.tasks, "task-1")
	if got, _ := params["agent"].(string); got != "codex" {
		t.Fatalf("dispatch should restore the stored agent choice, got %q", got)
	}
}
