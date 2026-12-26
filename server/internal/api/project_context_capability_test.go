//go:build !windows

package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/claude"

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
	if err := app.checkProjectClaudeSend(turn, req, &in); err != nil {
		t.Fatal(err)
	}
	want := capabilityWire{Cwd: work, Config: cfg, Builtin: true, Strict: true, Bash: "deny", File: "allow", Other: "deny", External: "deny"}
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
			err := app.checkProjectClaudeSend(turn, req, &v)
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
	if err := app.checkProjectClaudeSend(turn, req, &v); err == nil {
		t.Fatal("policy drift accepted")
	}
	req.Tools[0].Name = "router_read_resource"
	v = input()
	if err := app.checkProjectClaudeSend(turn, req, &v); err == nil || !strings.Contains(err.Error(), "whitelist") {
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
	if err := app.checkProjectClaudeSend(turn, send, &in); err != nil {
		t.Fatal(err)
	}
	if err := requireProjectReadSendEvidence(turn, "codex", send.Tools); err != nil {
		t.Fatal(err)
	}
	app.Kanban.SetRouterConfig(kanban.RouterConfig{Agent: "claude"})
	in = input()
	if err := app.checkProjectClaudeSend(turn, send, &in); err == nil {
		t.Fatal("changed workspace adapter accepted")
	}
	app.Kanban.SetRouterConfig(kanban.RouterConfig{Agent: "codex"})
	send.Tools = append(send.Tools, kanban.RouterToolSpec{Name: "router_start_runflow", Class: kanban.RouterToolWrite, Handler: spec.Handler})
	in = input()
	if err := app.checkProjectClaudeSend(turn, send, &in); err == nil {
		t.Fatal("mixed write tools accepted")
	}
	pool.UpdateConfig(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	if _, err := app.ProjectCodexReadCapability(req); err == nil {
		t.Fatal("wrong adapter protocol accepted")
	}
}
