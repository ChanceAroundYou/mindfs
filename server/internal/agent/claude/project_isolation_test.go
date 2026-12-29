package claude

import (
	"context"
	"encoding/json"
	"testing"

	sdk "github.com/roasbeef/claude-agent-sdk-go"
	"mindfs/server/internal/agent/types"
)

func TestProjectClaudeIsolation(t *testing.T) {
	const name = types.RouterToolPrefix + "router_read_file"
	empty := ""
	policy := &types.ToolPolicy{ProjectClaude: true, DenyByDefault: true, BuiltinTools: &empty, AllowedTools: []string{name}}
	calls := 0
	o := OpenOptions{AgentName: "claude", RootPath: t.TempDir(), ConfigDir: t.TempDir(), ToolPolicy: policy,
		Tools: []types.ToolSpec{{Name: "router_read_file", Handler: func(context.Context, json.RawMessage) (string, error) { calls++; return "ok", nil }}}}
	policy.AllowedTools[0] = types.RouterToolPrefix + "*"
	if _, err := newProjectGate(&o); err == nil {
		t.Fatal("accepted wildcard")
	}
	policy.AllowedTools[0] = name
	policy.DenyByDefault = false
	if _, err := newProjectGate(&o); err == nil {
		t.Fatal("accepted permissive policy")
	}
	policy.DenyByDefault = true
	gate, err := newProjectGate(&o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Tools[0].Handler(t.Context(), nil); err == nil || calls != 0 {
		t.Fatal("handler ran before admission")
	}
	s := &session{toolPolicy: policy}
	for _, tool := range []string{"Bash", "mcp__other__read", types.RouterToolPrefix + "router_start_runflow"} {
		if _, ok := s.handleCanUseTool(t.Context(), sdk.ToolPermissionRequest{ToolName: tool}).(sdk.PermissionDeny); !ok {
			t.Fatalf("allowed %s", tool)
		}
	}
	init := sdk.SystemMessage{Subtype: "init", SessionID: "session", Cwd: gate.work, PermissionMode: sdk.PermissionModeDefault, Tools: []string{name}, MCPServers: []sdk.MCPServerInfo{{Name: types.RouterMCPServerName, Status: "connected"}}}
	if done, err := gate.observe(init); done || err != nil {
		t.Fatalf("init: %v", err)
	}
	for label, change := range map[string]func(*sdk.SystemMessage){
		"cwd":        func(m *sdk.SystemMessage) { m.Cwd = gate.config },
		"session":    func(m *sdk.SystemMessage) { m.SessionID = "other" },
		"permission": func(m *sdk.SystemMessage) { m.PermissionMode = "bypassPermissions" },
		"external": func(m *sdk.SystemMessage) {
			m.MCPServers = append(m.MCPServers, sdk.MCPServerInfo{Name: "external", Status: "connected"})
		},
		"disconnected": func(m *sdk.SystemMessage) { m.MCPServers = nil },
		"builtin":      func(m *sdk.SystemMessage) { m.Tools = []string{name, "Bash"} },
		"duplicate":    func(m *sdk.SystemMessage) { m.Tools = []string{name, name} },
		"missing":      func(m *sdk.SystemMessage) { m.Tools = nil },
	} {
		m := init
		change(&m)
		if gate.checkInit(m) == nil {
			t.Errorf("accepted %s drift", label)
		}
	}
	result := sdk.ResultMessage{Subtype: "success", SessionID: "session", Usage: &sdk.NonNullableUsage{}}
	if _, err := gate.observe(result); err == nil {
		t.Fatal("accepted missing cost response")
	}
	gate.costSeen = true
	for _, usage := range []*sdk.NonNullableUsage{nil, {InputTokens: 10}, {OutputTokens: 1}, {CacheReadInputTokens: 1}, {CacheCreationInputTokens: 1}} {
		result.Usage = usage
		if _, err := gate.observe(result); err == nil {
			t.Fatalf("accepted usage %+v", usage)
		}
	}

	result.Usage = &sdk.NonNullableUsage{}
	result.TotalCostUSD = 0.01
	if _, err := gate.observe(result); err == nil {
		t.Fatal("accepted prior cost in fresh session")
	}
	gate.resumeID = "session"
	if done, err := gate.observe(result); !done || err != nil {
		t.Fatalf("resume with historical cost: %v", err)
	}
	result.DurationAPIMs = 1
	if _, err := gate.observe(result); err == nil {
		t.Fatal("accepted API call during resume")
	}
}

func TestProjectClaudeToolSet(t *testing.T) {
	empty := ""
	policy := &types.ToolPolicy{ProjectClaude: true, DenyByDefault: true, BuiltinTools: &empty}
	o := OpenOptions{AgentName: "claude", RootPath: t.TempDir(), ConfigDir: t.TempDir(), ToolPolicy: policy}
	for _, name := range []string{"project_find_files", "project_tasks", "project_create_task", "project_manage", "project_record_acceptance", "project_request_repair", "project_complete_task", "project_archive_task", "project_control_node", "project_review", "project_schedule_check", "project_control_run", "project_unknown"} {
		policy.AllowedTools = []string{types.RouterToolPrefix + name}
		o.Tools = []types.ToolSpec{{Name: name, Handler: func(context.Context, json.RawMessage) (string, error) { return "", nil }}}
		if _, err := newProjectGate(&o); (err != nil) != (name == "project_unknown") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
