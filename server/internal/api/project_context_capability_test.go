//go:build !windows

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/controlsync/projectref"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// 只替换 CLI 对端。先完成权限问答再确认初始化，避免靠轮询取证。
const capabilityPeer = `#!/usr/bin/env python3
import json,sys,os,time
init=json.loads(next(sys.stdin))
assert init['request']['subtype']=='initialize'
args=sys.argv[1:]
def ask(name):
    print(json.dumps(dict(type='control_request',request_id=name,request=dict(subtype='can_use_tool',tool_name=name,input={},tool_use_id=name))),flush=True)
    response=json.loads(next(sys.stdin))['response']
    assert response['request_id']==name
    return response['response']['behavior']
evidence=dict(cwd=os.getcwd(),config=os.environ.get('CLAUDE_CONFIG_DIR',''),
    builtin='--tools' in args and args[args.index('--tools')+1]=='',
    strict='--strict-mcp-config' in args and '--mcp-config' not in args and init['request'].get('sdkMcpServers',[])==['mindfs_router'],
    bash=ask('Bash'),file=ask('mcp__mindfs_router__router_read_file'),other=ask('mcp__mindfs_router__router_read_resource'),external=ask('mcp__external__read'))
with open(os.environ['OBS'],'w') as out: json.dump(evidence,out)
time.sleep(.03)
print(json.dumps(dict(type='control_response',response=dict(subtype='success',request_id=init['request_id'],response={}))),flush=True)
for line in sys.stdin: pass
`

type capabilityWire struct {
	Cwd, Config, Bash, File, Other, External string
	Builtin, Strict                          bool
}

func observeClaude(t *testing.T, cli string, in usecase.SendMessageInput) capabilityWire {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	obs := filepath.Join(t.TempDir(), "wire")
	sess, err := claude.NewRuntime().OpenSession(ctx, claude.OpenOptions{AgentName: in.Agent, SessionKey: "isolated", Model: "fake", Command: cli, RootPath: in.RuntimeRootPath, ConfigDir: in.ConfigDir, Tools: in.Tools, ToolPolicy: in.ToolPolicy, Env: map[string]string{"OBS": obs}})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	raw, err := os.ReadFile(obs)
	if err != nil {
		t.Fatal(err)
	}
	var wire capabilityWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestLCProjectClaudeCapability(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	cli := filepath.Join(dir, "peer")
	if err := os.WriteFile(cli, []byte(capabilityPeer), 0700); err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, AccountDir: dir, Agents: pool}
	defer app.ReleaseRootResources(root.ID)
	turn := &kanban.ProjectContextTurn{ProjectID: "project", ContextKey: kanban.ProjectMainContextKey, RootID: root.ID}
	cfg, work, err := app.projectContextDirs(turn.ProjectID, turn.ContextKey)
	if err != nil {
		t.Fatal(err)
	}
	spec := kanban.RouterToolSpec{Name: "router_read_file", Class: kanban.RouterToolRead, Handler: func(context.Context, json.RawMessage) (string, error) { return "", nil }}
	req := kanban.RouterAgentRequest{Agent: "claude", Tools: []kanban.RouterToolSpec{spec}, ToolPolicy: kanban.DefaultRouterToolPolicy()}
	input := func() usecase.SendMessageInput {
		return usecase.SendMessageInput{RootID: root.ID, Agent: req.Agent, TurnScopedTools: true, ConfigDir: cfg, RuntimeRootPath: work, Tools: routerAgentToolSpecs(req.Tools), ToolPolicy: routerAgentToolPolicy(req.ToolPolicy)}
	}
	in := input()
	if err := app.checkProjectSend(context.Background(), turn, req, &in); err != nil {
		t.Fatal(err)
	}
	want := capabilityWire{Cwd: work, Config: cfg, Builtin: true, Strict: true, Bash: "deny", File: "allow", Other: "deny", External: "deny"}
	if !in.ToolPolicy.ProjectClaude {
		t.Fatal("missing project isolation")
	}
	in.ToolPolicy.ProjectClaude = false // wire fixture only; real launch is exercised separately
	if got := observeClaude(t, cli, in); got != want {
		t.Fatalf("wire %+v want %+v", got, want)
	}
	for _, tc := range []struct {
		name   string
		change func(*usecase.SendMessageInput)
		reason string
	}{
		{"policy", func(v *usecase.SendMessageInput) { v.ToolPolicy = nil }, "policy"},
		{"builtin", func(v *usecase.SendMessageInput) { v.ToolPolicy.BuiltinTools = nil }, "builtin"},
		{"external", func(v *usecase.SendMessageInput) { v.Tools = nil }, "handler"},
		{"cwd", func(v *usecase.SendMessageInput) { v.RuntimeRootPath = t.TempDir() }, "directory"},
		{"config", func(v *usecase.SendMessageInput) { v.ConfigDir = "" }, "config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := input()
			tc.change(&v)
			err := app.checkProjectSend(context.Background(), turn, req, &v)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("unexpected gate: %v", err)
			}
			got := observeClaude(t, cli, v)
			if map[string]bool{"policy": got.Bash == "allow", "builtin": !got.Builtin, "external": !got.Strict, "cwd": got.Cwd != work, "config": got.Config != cfg}[tc.name] == false {
				t.Fatalf("mutation not observed: %+v", got)
			}
		})
	}
	v := input()
	v.ToolPolicy.AllowedTools = append(v.ToolPolicy.AllowedTools, "Bash")
	if err := app.checkProjectSend(context.Background(), turn, req, &v); err == nil {
		t.Fatal("policy drift accepted")
	}
	req.Tools[0].Name = "router_view_image"
	v = input()
	if err := app.checkProjectSend(context.Background(), turn, req, &v); err == nil || !strings.Contains(err.Error(), "whitelist") {
		t.Fatalf("Claude accepted image callback with the wrong action: %v", err)
	}
	req.Tools[0].Action = "view_image"
	v = input()
	if err := app.checkProjectSend(context.Background(), turn, req, &v); err != nil {
		t.Fatalf("valid project image reader rejected: %v", err)
	}
	req.Tools[0].Action = "read_resource"
	req.Tools[0].Name = "router_read_resource"
	v = input()
	if err := app.checkProjectSend(context.Background(), turn, req, &v); err == nil || !strings.Contains(err.Error(), "whitelist") {
		t.Fatalf("unlisted tool: %v", err)
	}
}

// A verified grant from an alternate source must not bypass the production
// launch boundary. Refusal precedes session creation or provider contact.
func TestLCProjectClaudeReadSendNeedsRuntimeEvidence(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "never-launch")
	marker := filepath.Join(dir, "launched")
	t.Setenv("MINDFS_CAPABILITY_TEST_MARKER", marker)
	if err := os.WriteFile(cli, []byte("#!/bin/sh\n: > \"$MINDFS_CAPABILITY_TEST_MARKER\"\nexit 93\n"), 0700); err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, AccountDir: dir, Agents: pool}
	defer app.ReleaseRootResources(root.ID)
	turn := &kanban.ProjectContextTurn{
		ProjectID: "project", ContextKey: kanban.ProjectMainContextKey,
		RootID: root.ID, SessionKey: "must-not-create", TurnID: "turn",
	}
	for _, name := range []string{"router_read_file", "router_read_log", "router_read_git_diff"} {
		t.Run(name, func(t *testing.T) {
			req := kanban.RouterAgentRequest{
				RootID: root.ID, Agent: "claude", Prompt: "question", DeveloperInstructions: "instructions",
				ToolPolicy: kanban.DefaultRouterToolPolicy(),
				Tools: []kanban.RouterToolSpec{{Name: name, Class: kanban.RouterToolRead, Handler: func(context.Context, json.RawMessage) (string, error) {
					t.Fatal("unverified read handler was called")
					return "", nil
				}}},
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := app.runProjectContextRouterTurn(ctx, req, turn)
			if !errors.Is(err, kanban.ErrRouterReadCapabilityUnverified) || !strings.Contains(err.Error(), "live session evidence") {
				t.Fatalf("missing runtime admission: %v", err)
			}
		})
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unverified read started a Claude process: %v", err)
	}
	uc := &usecase.Service{Registry: app}
	if existing, _, _ := uc.GetSession(t.Context(), usecase.GetSessionInput{RootID: root.ID, Key: turn.SessionKey}); existing != nil {
		t.Fatal("unverified read created a Router session")
	}
}

func TestLCProjectCodexCapability(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("model_provider='fixture'\n[model_providers.fixture]\nwire_api='responses'\nenv_key='TEST_CODEX_KEY'\nbase_url='http://127.0.0.1:1/v1'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CODEX_KEY", "fixture")
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, AccountDir: dir, Agents: pool}
	app.Kanban = kanban.NewService(app)
	app.Kanban.SetRouterConfig(kanban.RouterConfig{Agent: "codex"})
	defer app.ReleaseRootResources(root.ID)
	req := kanban.ProjectDialogReadGrantRequest{Adapter: "codex", ProjectID: "project", ContextKey: kanban.ProjectMainContextKey, RootPath: root.RootPath}
	if err := checkCodexTempRoot(os.TempDir()); err == nil {
		t.Fatal("project root containing codex cwd accepted")
	}
	cap, err := app.ProjectCodexReadCapability(req)
	if err != nil || !cap.Verified || cap.Adapter != "codex" {
		t.Fatalf("capability: %+v %v", cap, err)
	}
	turn := &kanban.ProjectContextTurn{ProjectID: req.ProjectID, ContextKey: req.ContextKey, RootID: root.ID}
	cfg, work, err := app.projectContextDirs(req.ProjectID, req.ContextKey)
	if err != nil {
		t.Fatal(err)
	}
	spec := kanban.RouterToolSpec{Name: "router_read_file", Class: kanban.RouterToolRead, Handler: func(context.Context, json.RawMessage) (string, error) { return "", nil }}
	send := kanban.RouterAgentRequest{Agent: "codex", Tools: []kanban.RouterToolSpec{spec}, ToolPolicy: kanban.DefaultRouterToolPolicy()}
	input := func() usecase.SendMessageInput {
		return usecase.SendMessageInput{RootID: root.ID, Agent: "codex", TurnScopedTools: true, ConfigDir: cfg, RuntimeRootPath: work, Tools: routerAgentToolSpecs(send.Tools), ToolPolicy: routerAgentToolPolicy(send.ToolPolicy)}
	}
	in := input()
	if err := app.checkProjectSend(context.Background(), turn, send, &in); err != nil {
		t.Fatal(err)
	}
	if err := requireProjectReadSendEvidence(turn, "codex", send.Tools); err != nil {
		t.Fatal(err)
	}
	app.Kanban.SetRouterConfig(kanban.RouterConfig{Agent: "claude"})
	in = input()
	if err := app.checkProjectSend(context.Background(), turn, send, &in); err == nil {
		t.Fatal("changed workspace adapter accepted")
	}
	app.Kanban.SetRouterConfig(kanban.RouterConfig{Agent: "codex"})
	send.Tools = append(send.Tools, kanban.RouterToolSpec{Name: "router_start_runflow", Class: kanban.RouterToolWrite, Handler: spec.Handler})
	in = input()
	if err := app.checkProjectSend(context.Background(), turn, send, &in); err == nil {
		t.Fatal("mixed write tools accepted")
	}
	pool.UpdateConfig(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	if _, err := app.ProjectCodexReadCapability(req); err == nil {
		t.Fatal("wrong adapter protocol accepted")
	}
}

// Full project-dialog turn through the real local Codex app-server and a fake
// Responses service. The provider sees exactly the project read functions.
func TestLCProjectCodexReadDialog(t *testing.T) {
	t.Run("read", func(t *testing.T) { checkCodexDialog(t, false, false) })
	t.Run("workspace_intake", func(t *testing.T) { checkCodexDialog(t, true, false) })
}

func TestProjectCodexQuery(t *testing.T) { checkCodexDialog(t, true, true) }

func seedObservedTask(t *testing.T, svc *kanban.Service, root string) {
	t.Helper()
	store, err := svc.TaskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	const id = "task_d83d19ce2859f201"
	if _, err = store.CreateTask(t.Context(), kanban.Task{ID: id, RootID: root, TaskNumber: 295, Name: "archived-evidence", Status: kanban.StatusSuccess}, kanban.TaskEvent{ID: "created", TaskID: id, Type: "created", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SetTaskArchived(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
}

func TestProjectCodexImage(t *testing.T) { checkCodexDialogMode(t, true, false, true) }
func checkCodexDialog(t *testing.T, intake, query bool) {
	checkCodexDialogMode(t, intake, query, false)
}
func checkCodexDialogMode(t *testing.T, intake, query, vision bool) {
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex app-server unavailable")
	}
	effort, fast, tier := "high", "off", ""
	if intake && !query && !vision {
		fast, tier = "on", "priority"
	}
	var requests atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Tools []struct {
				Name       string
				Strict     *bool
				Parameters struct {
					Properties map[string]any
					Required   []string
				}
			}
			Input       json.RawMessage
			Reasoning   struct{ Effort string }
			ServiceTier string `json:"service_tier"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if intake && (body.Reasoning.Effort != effort || body.ServiceTier != tier) {
			t.Errorf("actual request effort/tier %q/%q, want %q/%q", body.Reasoning.Effort, body.ServiceTier, effort, tier)
		}
		names := map[string]bool{}
		for _, tool := range body.Tools {
			names[tool.Name] = true
			if tool.Name == "project_tasks" && (tool.Strict == nil || *tool.Strict || len(tool.Parameters.Required) > 0 || tool.Parameters.Properties["task"] == nil || tool.Parameters.Properties["task_id"] != nil) {
				t.Errorf("unexpected task schema: %+v", tool)
			}
		}
		expected := 3
		if intake {
			expected = 16
			if !names["router_browser_inspect"] || !names["router_view_image"] || !names["router_read_attachment"] || !names["router_list_attachments"] || !names["router_read_resource"] || !names["project_create_task"] || !names["project_tasks"] || !names["project_find_files"] {
				t.Errorf("missing workspace tools: %v", names)
			}
		}
		if len(names) != expected || !names["router_read_file"] || !names["router_read_log"] || !names["router_read_git_diff"] {
			t.Errorf("unexpected tools: %v", names)
			w.WriteHeader(400)
			return
		}
		item := `{"type":"function_call","name":"router_read_file","id":"fc_1","arguments":"{\"path\":\"note.txt\"}","call_id":"call_a"}`
		evidence := "project-evidence"
		if intake {
			item = `{"type":"function_call","name":"project_create_task","id":"fc_1","arguments":"{\"name\":\"intake\"}","call_id":"call_a"}`
			evidence = "proposal_queued"
		}
		if query {
			item = `{"type":"function_call","name":"project_tasks","id":"fc_1","arguments":"{\"task\":\"task_d83d19ce2859f201\"}","call_id":"call_a"}`
			evidence = "archived-evidence"
		}
		if vision {
			item = `{"type":"function_call","name":"router_view_image","id":"fc_1","arguments":"{\"order\":1}","call_id":"call_a"}`
			evidence = `"type":"input_image"`
		}
		if requests.Add(1) > 1 {
			if vision && (!strings.Contains(string(body.Input), `"image_url":"data:image/`) || !strings.Contains(string(body.Input), `"type":"function_call_output"`)) {
				t.Error("no native image returned from dynamic tool")
			}
			if !strings.Contains(string(body.Input), evidence) {
				t.Error("read result missing from next request")
			}
			item = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"received"}]}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", `{"type":"response.created","response":{"id":"r1"}}`, `{"type":"response.output_item.done","item":`+item+`}`, `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+item+`],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30}}}`)
	}))
	defer mock.Close()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("TEST_CODEX_KEY", "fixture")
	cfg := fmt.Sprintf("model_provider='fixture'\n[model_providers.fixture]\nwire_api='responses'\nenv_key='TEST_CODEX_KEY'\nbase_url='%s/v1'\n", mock.URL)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("project-evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, Agents: pool, AccountDir: dir}
	defer app.ReleaseRootResources(root.ID)
	svc := kanban.NewService(singleRootProviderT{root: root})
	app.Kanban = svc
	svc.SetRouterAgent(app)
	svc.SetRouterConfig(kanban.RouterConfig{Agent: "codex", Model: "gpt-6.3-astra", Mode: kanban.RouterModeRoute})
	defer svc.RouterServiceForRoot(root.ID).Close()
	ref := projectref.ProjectRef{ProjectID: "proj_codex", RootID: root.ID, NodeID: "local", RootInstance: "instance", Revision: 1}
	cap, err := app.ProjectCodexReadCapability(kanban.ProjectDialogReadGrantRequest{Adapter: "codex", ProjectID: ref.ProjectID, ContextKey: kanban.ProjectMainContextKey, RootPath: root.RootPath})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetProjectDialogReadGrant(&kanban.ProjectDialogReadGrant{ActorID: "owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	input := kanban.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Body: "读取 note.txt", Origin: kanban.ProjectDialogOriginUser, Source: "test", ClientMessageID: "read"}
	if query {
		seedObservedTask(t, svc, root.ID)
	}
	var called atomic.Int32
	if intake {
		input.Body = "请派发任务"
		input.Source = "workspace"
		input.Timeline = "project-main"
		svc.SetApprovalCreator(&recordingApprovalCreator{})
		svc.SetApprovalUserProvider(func() string { return "owner" })
		svc.ProjectTaskIntake = func(ctx context.Context, c kanban.ProjectContext, name, body string, check func() error) (string, error) {
			if c.Ref != ref || name != "intake" || body != input.Body || check() != nil {
				return "", errors.New("invalid intake binding")
			}
			called.Add(1)
			return "task_test", nil
		}
	}
	if vision {
		input.Body = "看看图片\n[file: .mindfs/upload/2026-12-27/shot (1).png]"
		path, err := root.MetaFileAbsolutePath("upload/2026-12-27/shot (1).png")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = png.Encode(file, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
			t.Fatal(err)
		}
		file.Close()
	}
	msg, queued, err := svc.PostProjectDialogMessage(t.Context(), input)
	if err != nil || !queued {
		t.Fatalf("post: %v queued=%v", err, queued)
	}
	if intake {
		c, ok, err := svc.ResolveProjectContext(t.Context(), root.ID, ref.ProjectID, kanban.ProjectMainContextKey)
		if err != nil || !ok {
			t.Fatal(err)
		}
		if err = svc.SelectProjectRouterSettings(t.Context(), c, "codex", "gpt-6.3-astra", &effort, &fast); err != nil {
			t.Fatal(err)
		}
	}
	result, err := svc.RunProjectDialogTurn(t.Context(), msg, 20*time.Second)
	if err != nil {
		t.Fatalf("project codex turn: %v", err)
	}
	if intake && !query && !vision && called.Load() != 1 {
		t.Fatal("intake not executed exactly once")
	}
	if result.Result.FinalText != "received" || requests.Load() != 2 || result.Session.Agent != "codex" {
		t.Fatalf("result=%+v requests=%d", result, requests.Load())
	}
}

func TestProjectCloseoutToolWhitelist(t *testing.T) {
	for _, name := range []string{"project_record_acceptance", "project_complete_task", "project_archive_task", "project_request_repair", "project_control_node", "project_review", "project_schedule_check", "project_control_run"} {
		handler := func(context.Context, json.RawMessage) (string, error) { return "", nil }
		if !projectWriteTool(name) {
			t.Fatalf("%s not recognized as write", name)
		}
		specs := []kanban.RouterToolSpec{{Name: name, Class: kanban.RouterToolWrite, Handler: handler}}
		if err := checkProjectTools(specs, routerAgentToolSpecs(specs)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		specs[0].Class = kanban.RouterToolRead
		if err := checkProjectTools(specs, routerAgentToolSpecs(specs)); err == nil {
			t.Fatalf("%s accepted as read", name)
		}
	}
	if projectWriteTool("project_unknown") {
		t.Fatal("unknown write tool accepted")
	}
}
