package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	sdk "github.com/roasbeef/claude-agent-sdk-go"
	"mindfs/server/internal/agent/types"
)

// Filter at the runner boundary: the SDK's default subprocess transport
// prepends os.Environ even when WithEnv supplies a complete map.
type projectRunner struct {
	sdk.SubprocessRunner
	work, config string
}

func (r projectRunner) Start(ctx context.Context, args, env []string, cwd string) (io.WriteCloser, io.ReadCloser, io.ReadCloser, error) {
	if cwd != r.work {
		return nil, nil, nil, errors.New("project cwd changed")
	}
	clean := map[string]string{}
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "PATH", "SystemRoot", "SYSTEMROOT", "WINDIR", "LANG", "LC_ALL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_AGENT_SDK_VERSION":
			clean[key] = value
		}
	}
	for _, key := range []string{"HOME", "USERPROFILE", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "TMPDIR", "TMP", "TEMP"} {
		clean[key] = r.config
	}
	clean["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	clean["DISABLE_TELEMETRY"] = "1"
	clean["ENABLE_TOOL_SEARCH"] = "false"
	filtered := make([]string, 0, len(clean))
	for k, v := range clean {
		filtered = append(filtered, k+"="+v)
	}
	return r.SubprocessRunner.Start(ctx, args, filtered, cwd)
}

func projectDirectory(parent string) (string, error) {
	if !filepath.IsAbs(parent) {
		return "", errors.New("project isolation requires an absolute directory")
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != filepath.Clean(parent) {
		return "", errors.New("project isolation directory changed")
	}
	return os.MkdirTemp(parent, "sdk-")
}

type projectGate struct {
	initID       string
	resumeID     string
	costSeen     bool
	result       chan error
	ready        atomic.Bool
	names        []string
	work, config string
}

func newProjectGate(o *OpenOptions) (*projectGate, error) {
	p := o.ToolPolicy
	if o.AgentName != "claude" || p == nil || !p.DenyByDefault || p.BuiltinTools == nil || *p.BuiltinTools != "" ||
		len(o.Args) > 0 || o.PlanMode || o.WorkerLease != nil || o.ForkSessionID != "" || o.ResumeMessageID != "" ||
		len(o.Tools) == 0 || len(p.AllowedTools) != len(o.Tools) {
		return nil, errors.New("invalid Claude project policy")
	}
	g := &projectGate{result: make(chan error, 1)}
	o.Tools = slices.Clone(o.Tools)
	for i, t := range o.Tools {
		name := types.RouterToolPrefix + t.Name
		switch t.Name {
		case "router_read_file", "router_read_log", "router_read_git_diff", "router_start_runflow":
		default:
			return nil, errors.New("unknown project tool")
		}
		if t.Handler == nil || !slices.Contains(p.AllowedTools, name) || !p.Allows(name) || slices.Contains(g.names, name) {
			return nil, errors.New("invalid project tool binding")
		}
		g.names = append(g.names, name)
		o.Tools[i].Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
			if !g.ready.Load() {
				return "", errors.New("project initialization incomplete")
			}
			return t.Handler(ctx, args)
		}
	}
	// Keep the project-specific transcript across turn-scoped processes.
	for _, path := range []string{o.RootPath, o.ConfigDir} {
		if real, err := filepath.EvalSymlinks(path); err != nil || !filepath.IsAbs(path) || real != path {
			return nil, errors.New("Claude project directory changed")
		}
	}
	g.work, g.config = o.RootPath, o.ConfigDir
	g.resumeID = o.ResumeSessionID
	return g, nil
}

func (g *projectGate) options(opts []sdk.Option, cmd, instructions string) ([]sdk.Option, error) {
	path, err := exec.LookPath(cmd)
	if err != nil {
		return nil, err
	}
	empty := ""
	args := map[string]*string{
		"bare": nil, "tools": &empty, "setting-sources": &empty,
	}
	if instructions != "" {
		args["append-system-prompt"] = &instructions
	}
	opts = append(opts, sdk.WithPermissionMode(sdk.PermissionModeDefault), sdk.WithExtraArgs(args))
	config := sdk.DefaultOptions()
	for _, apply := range opts {
		apply(&config)
	}
	runner := projectRunner{sdk.NewLocalSubprocessRunner(path), g.work, g.config}
	return append(opts, sdk.WithTransport(sdk.NewSubprocessTransportWithRunner(runner, &config))), nil
}

func (g *projectGate) checkInit(m sdk.SystemMessage) error {
	if m.SessionID == "" || (g.resumeID != "" && g.resumeID != m.SessionID) || (g.initID != "" && m.SessionID != g.initID) || m.Cwd != g.work || m.PermissionMode != sdk.PermissionModeDefault ||
		len(m.MCPServers) != 1 || m.MCPServers[0].Name != types.RouterMCPServerName || m.MCPServers[0].Status != "connected" {
		return errors.New("Claude project init: cwd, session, permissions or MCP mismatch")
	}
	names := slices.Clone(m.Tools)
	slices.Sort(names)
	expected := slices.Clone(g.names)
	slices.Sort(expected)
	if !slices.Equal(names, expected) {
		return errors.New("Claude project init: tool inventory mismatch")
	}
	return nil
}

// /cost is a local CLI command. It yields the effective system/init inventory
// that the SDK initialize response omits. The same stream must finish this
// zero-usage command before any user input or tool handler is released.
func (g *projectGate) verify(ctx context.Context, stream *sdk.Stream) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := stream.Send(ctx, "/cost"); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-g.result:
		return err
	}
}

// observe is called solely by the existing SDK reader, never by a second
// iterator (which would also spawn another send worker).
func (g *projectGate) observe(event sdk.Message) (bool, error) {
	switch m := event.(type) {
	case sdk.SystemMessage:
		if m.Subtype != "init" {
			return false, nil
		}
		if g.initID != "" {
			return false, errors.New("duplicate Claude init")
		}
		if err := g.checkInit(m); err != nil {
			return false, err
		}
		g.initID = m.SessionID
	case sdk.ResultMessage:
		// Cost and model totals include prior turns on --resume. Usage and
		// API duration belong to this command and must still be zero.
		unexpectedTotals := g.resumeID == "" && (m.TotalCostUSD != 0 || len(m.ModelUsage) != 0)
		if g.initID == "" || g.initID != m.SessionID || m.IsError || m.Subtype != "success" || m.DurationAPIMs != 0 || unexpectedTotals || !g.costSeen ||
			m.Usage == nil || *m.Usage != (sdk.NonNullableUsage{}) || len(m.PermissionDenials) != 0 {
			return false, errors.New("Claude project probe did not finish locally")
		}
		return true, nil
	case sdk.AssistantMessage:
		if g.initID == "" || g.costSeen || m.SessionID != g.initID || len(m.Message.Content) != 1 || m.Message.Content[0].Type != "text" || !strings.HasPrefix(m.Message.Content[0].Text, "Estimated cost:") {
			return false, errors.New("unexpected model response during Claude init")
		}
		g.costSeen = true
	}
	return false, nil
}

// ProbeProjectIsolation uses a disconnected provider, never real credentials.
func ProbeProjectIsolation(ctx context.Context, command, work, config string) error {
	work, err := projectDirectory(work)
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	config, err = projectDirectory(config)
	if err != nil {
		return err
	}
	defer os.RemoveAll(config)
	empty := ""
	p := &types.ToolPolicy{DenyByDefault: true, BuiltinTools: &empty}
	o := OpenOptions{AgentName: "claude", Command: command, SessionKey: "project-isolation", RootPath: work, ConfigDir: config, ToolPolicy: p,
		Env: map[string]string{"ANTHROPIC_API_KEY": "offline-probe", "ANTHROPIC_AUTH_TOKEN": "", "ANTHROPIC_BASE_URL": "http://127.0.0.1:0"}}
	for _, name := range []string{"router_read_file", "router_read_log", "router_read_git_diff"} {
		p.AllowedTools = append(p.AllowedTools, types.RouterToolPrefix+name)
		o.Tools = append(o.Tools, types.ToolSpec{Name: name, Description: "Offline isolation check", InputSchema: map[string]any{"type": "object"}, Handler: func(context.Context, json.RawMessage) (string, error) {
			return "", errors.New("probe has no data access")
		}})
	}
	p.ProjectClaude = true
	sess, err := NewRuntime().OpenSession(ctx, o)
	if err != nil {
		return err
	}
	return sess.Close()
}
