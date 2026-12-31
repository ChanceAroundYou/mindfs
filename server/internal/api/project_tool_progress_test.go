package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

func TestProjectToolProgress(t *testing.T) {
	var progress projectToolProgress
	dir := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		t.Setenv(k, dir)
	}
	svc := mindfs.NewService(singleRootProviderT{root: fs.NewRootInfo("r", "r", dir)})
	svc.SetApprovalUserProvider(func() string { return "user" })
	turn := &mindfs.ProjectContextTurn{RootID: "r", ProjectID: "p", ContextKey: mindfs.ProjectMainContextKey, SessionKey: "s", TurnID: "dialog:m"}
	binding := mindfs.ProjectContext{RootID: "r", ProjectID: "p", ContextKey: turn.ContextKey, SessionKey: "s"}
	messages := []mindfs.WorkspaceExchange{{ID: "m", State: "consumed"}, {ID: "other", State: "received"}}
	calls := []mindfs.RouterToolSpec{{Name: "inspect_task", Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
		got := progress.snapshot(binding, messages, svc)
		if len(got["m"]) != 1 || got["m"][0].Status != "running" {
			t.Fatalf("missing live action: %v", got)
		}
		return "hidden output", nil
	}}}
	handler := progress.instrument(turn, calls, svc)[0].Handler
	out, err := handler(t.Context(), json.RawMessage(`{"input":"hidden argument"}`))
	if err != nil || out != "hidden output" {
		t.Fatal(err)
	}
	got := progress.snapshot(binding, messages, svc)
	raw, _ := json.Marshal(got)
	if len(got) != 1 || got["m"][0].Status != "complete" || strings.Contains(string(raw), "hidden") {
		t.Fatalf("projection: %s", raw)
	}
	binding.RootID = "other"
	if len(progress.snapshot(binding, messages, svc)) != 0 {
		t.Fatal("cross-root leak")
	}
	binding.RootID = "r"
	messages[0].State = "unverified"
	if len(progress.snapshot(binding, messages, svc)) != 0 {
		t.Fatal("unverified message exposed")
	}
}

// Run a fake adapter through the real dialog inbox, tool recorder and HTTP
// projection. Capture the tenth call before it returns, while the turn owns
// the stop target. No real tool, workflow or model runs.
type chatProgressAgent struct {
	lcDialogAgent
	progress *projectToolProgress
	svc      *mindfs.Service
	live     func()
	name     string
}

func (a *chatProgressAgent) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	turn, _ := mindfs.ProjectContextTurnFromContext(ctx)
	n := 0
	spec := mindfs.RouterToolSpec{Name: a.name, Handler: func(context.Context, json.RawMessage) (string, error) {
		n++
		if n == 10 {
			a.live()
		}
		return "private output", nil
	}}
	tool := a.progress.instrument(turn, []mindfs.RouterToolSpec{spec}, a.svc)[0]
	for range 10 {
		if _, err := tool.Handler(ctx, nil); err != nil {
			return mindfs.RouterAgentResult{}, err
		}
	}
	result, err := a.lcDialogAgent.RunRouterTurn(ctx, req)
	result.FinalText = "#297 工作流已启动，确认正在执行"
	return result, err
}

func TestProjectWorkspaceToolVisibility(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, dir)
	}
	root := fs.NewRootInfo("demo", "demo", dir)
	svc := mindfs.NewService(singleRootProviderT{root: root})
	svc.SetWriterGate(mindfs.NewWriterGate())
	app := &AppContext{Kanban: svc}
	agent := &chatProgressAgent{progress: &app.projectTools, svc: svc}
	svc.SetRouterConfig(mindfs.RouterConfig{Mode: mindfs.RouterModeShadow, Agent: "claude-test"}.Normalized())
	svc.SetRouterAgent(agent)
	t.Cleanup(svc.RouterServiceForRoot(root.ID).Close)
	ref := projectref.ProjectRef{ProjectID: "proj_chat", RootID: root.ID, NodeID: "local", RootInstance: root.ID, Revision: 1}
	const body = "请为当前任务 task_id=task_demo 提出工作流。\n#297 核对手机端项目对话，验证历史与实时记录，保留用户直接答复。\n\n执行配置（空值沿用默认）\n{\n  \"agent\": \"codex\",\n  \"model\": \"demo-model\",\n  \"effort\": \"high\",\n  \"mode\": \"workflow\"\n}"
	pilotInput := func(timeline string) mindfs.ProjectDialogMessage {
		t.Helper()
		msg, _, err := svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Origin: mindfs.ProjectDialogOriginUser,
			Source: "pilot", Timeline: timeline, Body: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	pilot := pilotInput("task-task_demo")
	main, ok, err := svc.ResolveProjectContext(ctx, root.ID, ref.ProjectID, mindfs.ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	app.ProjectPilotControl = &PilotControl{Workspace: func(context.Context, string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: root.ID, Main: main, Enabled: true, Ready: true, Active: true, ProjectID: main.ProjectID, Token: "demo", Model: "codex astra"}, nil
	}}
	h := (&HTTPHandler{AppContext: app}).Routes()
	read := func(label string) ProjectWorkspace {
		rec := doReq(t, h, "GET", "/api/project-workspace?root_id="+root.ID, "")
		var v ProjectWorkspace
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			t.Fatalf("workspace GET: %s", rec.Body.String())
		}
		t.Logf("TURN_%s=%s", label, strings.TrimSpace(rec.Body.String()))
		return v
	}
	run := func(msg mindfs.ProjectDialogMessage, name, label string) ProjectWorkspace {
		t.Helper()
		var current ProjectWorkspace
		agent.name = name
		agent.live = func() { current = read(label) }
		if _, err := svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
			t.Fatal(err)
		}
		if current.StopMessageID != msg.ID {
			t.Fatal("missing active turn", label)
		}
		return current
	}
	only := run(pilot, "project_inspect", "PILOT")
	if len(only.Messages) != 0 || len(only.Tools) != 0 {
		t.Errorf("pilot leaked %d rows and %d tools", len(only.Messages), len(only.Tools[pilot.ID]))
	}
	// The user posts the same bytes. Verify the receipt used for optimistic rendering.
	payload, err := json.Marshal(map[string]string{"action": "message", "body": body, "request_id": "same", "token": "demo"})
	if err != nil {
		t.Fatal(err)
	}
	sent := doReq(t, h, "POST", "/api/project-workspace?root_id="+root.ID, string(payload))
	all, err := svc.ProjectDialogMessages(ctx, root.ID, main.ProjectID, main.ContextKey)
	if err != nil || sent.Code != 204 || len(all) != 2 || all[0].ID != pilot.ID || all[0].Body != body {
		t.Fatalf("dialog history after send: %v, status=%d, error=%v", all, sent.Code, err)
	}
	user := all[1]
	if user.ID != sent.Header().Get("X-Project-Message-ID") || user.Source != "workspace" || user.Body != body {
		t.Fatal("incorrect user receipt", user)
	}
	direct := run(user, "inspect_task", "DIRECT")
	calls := direct.Tools[user.ID]
	if len(direct.Messages) != 1 || len(calls) != 10 || calls[9].Status != "running" {
		t.Errorf("wrong direct tools: %v", direct.Tools)
	}
	other := pilotInput("task-task_other")
	mixed := run(other, "project_inspect", "MIXED")
	final := read("DONE")
	for _, v := range []ProjectWorkspace{mixed, final} {
		if len(v.Messages) != 1 || v.Messages[0].ID != user.ID || v.Messages[0].Answer != "#297 工作流已启动，确认正在执行" {
			t.Errorf("wrong direct answer: %v", v.Messages)
		}
		group := v.Tools[user.ID]
		if len(v.Tools) != 1 || len(group) != 10 || len(calls) != 10 || group[9].ID != calls[9].ID || group[9].Status != "complete" || group[9].Name != "inspect_task" {
			t.Errorf("cross-turn tools: %v", v.Tools)
		}
	}
	result, err := svc.ProjectDialogResult(ctx, main, pilot.ID)
	if err != nil || result.Body != "#297 工作流已启动，确认正在执行" {
		t.Fatal("missing management receipt", err)
	}
}
