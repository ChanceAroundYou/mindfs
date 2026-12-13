package kanban

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type fakeDirectExecutorWithAgent struct {
	reply  string
	err    error
	body   string
	agent  string
	model  string
	effort string
	fast   string
	mode   string
	calls  int
	done   chan struct{}
}

func (f *fakeDirectExecutorWithAgent) RunDirectActivity(_ context.Context, _ Task, body string) (string, error) {
	f.calls++
	f.body = body
	f.agent = ""
	f.model = ""
	f.done <- struct{}{}
	return f.reply, f.err
}

func (f *fakeDirectExecutorWithAgent) RunDirectActivityWithAgent(_ context.Context, _ Task, body, agent string) (string, error) {
	f.calls++
	f.body = body
	f.agent = agent
	f.model = ""
	f.done <- struct{}{}
	return f.reply, f.err
}

func (f *fakeDirectExecutorWithAgent) RunDirectActivityWithSelection(_ context.Context, _ Task, body string, selection TurnSelection) (string, error) {
	f.calls++
	f.body = body
	f.agent = selection.Agent
	f.model = selection.Model
	f.effort = selection.Effort
	f.fast = selection.FastService
	f.mode = selection.Mode
	f.done <- struct{}{}
	return f.reply, f.err
}

func waitDirectCall(t *testing.T, direct *fakeDirectExecutorWithAgent) {
	t.Helper()
	select {
	case <-direct.done:
	case <-time.After(2 * time.Second):
		t.Fatal("direct executor was never invoked")
	}
}

func pollAgentReplyCompleted(t *testing.T, svc *ActivityService, id string) *TaskActivity {
	t.Helper()
	ctx := context.Background()
	var stored *TaskActivity
	var err error
	for i := 0; i < 50; i++ {
		stored, err = svc.activities.Get(ctx, id)
		if err == nil && stored.Status == ActivityStatusCompleted {
			return stored
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("activity %s never completed: %#v err=%v", id, stored, err)
	return nil
}

func TestActivityService_CreateUserActivity_AgentOverrideStoredAndPassed(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	direct := &fakeDirectExecutorWithAgent{reply: "好的", done: make(chan struct{}, 1)}
	f.service.SetDirectExecutor(direct)

	userAct, agentAct, err := f.service.CreateUserActivityWithAgent(ctx, "task-1", "换个 agent", CommentWorkflowChoiceDisabled, nil, "codex")
	if err != nil {
		t.Fatalf("CreateUserActivityWithAgent: %v", err)
	}
	waitDirectCall(t, direct)
	if direct.calls != 1 || direct.body != "换个 agent" || direct.agent != "codex" {
		t.Fatalf("direct executor got calls=%d body=%q agent=%q", direct.calls, direct.body, direct.agent)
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
	if stored := pollAgentReplyCompleted(t, f.service, agentAct.ID); stored.Body != "" {
		t.Fatalf("stored reply = %#v, want empty body (raw stays in the transcript)", stored)
	}
}

func TestActivityService_CreateUserActivity_ModelOverrideStoredAndPassed(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	direct := &fakeDirectExecutorWithAgent{reply: "好的", done: make(chan struct{}, 1)}
	f.service.SetDirectExecutor(direct)

	userAct, _, err := f.service.CreateUserActivityWithSelection(ctx, "task-1", "换个模型", CommentWorkflowChoiceDisabled, nil, TurnSelection{Agent: "codex", Model: "sonnet"})
	if err != nil {
		t.Fatalf("CreateUserActivityWithSelection: %v", err)
	}
	waitDirectCall(t, direct)
	if direct.agent != "codex" || direct.model != "sonnet" {
		t.Fatalf("direct executor got agent=%q model=%q, want codex/sonnet", direct.agent, direct.model)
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

func TestActivityService_CreateUserActivity_EffortFastModeStoredAndPassed(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	direct := &fakeDirectExecutorWithAgent{reply: "好的", done: make(chan struct{}, 1)}
	f.service.SetDirectExecutor(direct)

	userAct, _, err := f.service.CreateUserActivityWithSelection(ctx, "task-1", "换个档位", CommentWorkflowChoiceDisabled, nil, TurnSelection{
		Agent:       "codex",
		Model:       "sonnet[1m]",
		Effort:      "high",
		FastService: "on",
		Mode:        "acceptEdits",
	})
	if err != nil {
		t.Fatalf("CreateUserActivityWithSelection: %v", err)
	}
	waitDirectCall(t, direct)
	if direct.effort != "high" || direct.fast != "on" || direct.mode != "acceptEdits" {
		t.Fatalf("direct executor got effort=%q fast=%q mode=%q, want high/on/acceptEdits", direct.effort, direct.fast, direct.mode)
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

	direct := &fakeDirectExecutorWithAgent{reply: "完成", done: make(chan struct{}, 1)}
	f.service.SetDirectExecutor(direct)

	agentAct, err := f.service.dispatchLegacyActivity(ctx, Task{ID: "task-1", RootID: f.root.ID}, userAct, nil, nil)
	if err != nil {
		t.Fatalf("dispatchLegacyActivity: %v", err)
	}
	waitDirectCall(t, direct)
	if direct.agent != "codex" || direct.model != "sonnet" {
		t.Fatalf("dispatch should restore the stored selection, got %q/%q", direct.agent, direct.model)
	}
	pollAgentReplyCompleted(t, f.service, agentAct.ID)
}

func TestActivityService_CreateUserActivity_NoAgentOverrideKeepsLegacyPath(t *testing.T) {
	ctx := context.Background()
	f := setupActivityService(t)
	direct := &fakeDirectExecutorWithAgent{reply: "好的", done: make(chan struct{}, 1)}
	f.service.SetDirectExecutor(direct)

	userAct, _, err := f.service.CreateUserActivity(ctx, "task-1", "普通留言", CommentWorkflowChoiceDisabled, nil)
	if err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	waitDirectCall(t, direct)
	if direct.calls != 1 || direct.body != "普通留言" || direct.agent != "" {
		t.Fatalf("legacy path should not pass agent override, calls=%d body=%q agent=%q", direct.calls, direct.body, direct.agent)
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
	// payload 里恢复这个选择，而不是按默认 Agent 派发（Router 改道同理）。
	userAct := &TaskActivity{
		ID:             "act-user-agent",
		TaskID:         "task-1",
		RootID:         "root-1",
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
		RootID:    "root-1",
		Type:      ActivityTypeAgentReply,
		Status:    ActivityStatusPending,
		ReplyToID: userAct.ID,
		Author:    "agent",
		Role:      RoleAgent,
	}
	if err := f.service.activities.Insert(ctx, agentAct); err != nil {
		t.Fatalf("Insert agent: %v", err)
	}

	direct := &fakeDirectExecutorWithAgent{reply: "完成", done: make(chan struct{}, 1)}
	f.service.SetDirectExecutor(direct)

	if _, err := f.service.dispatchLegacyActivity(ctx, Task{ID: "task-1", RootID: "root-1"}, userAct, nil, agentAct); err != nil {
		t.Fatalf("dispatchLegacyActivity: %v", err)
	}
	waitDirectCall(t, direct)
	if direct.agent != "codex" {
		t.Fatalf("dispatch should restore the stored agent choice, got %q", direct.agent)
	}
	pollAgentReplyCompleted(t, f.service, agentAct.ID)
}
