package api

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
)

// CheckProjectClaudeAdapter 按池当前配置核对实际协议，不以显示名推断能力。
func CheckProjectClaudeAdapter(pool *agent.Pool, name string) error {
	if pool == nil || name == "" {
		return errors.New("workspace agent pool or adapter missing")
	}
	var found bool
	for _, def := range pool.Config().Agents {
		if def.Name != name {
			continue
		}
		if found {
			return errors.New("ambiguous workspace agent definition")
		}
		found = true
		if def.Protocol != agent.ProtocolClaudeSDK {
			return fmt.Errorf("unsupported adapter protocol %q", def.Protocol)
		}
		if strings.TrimSpace(def.Command) == "" {
			return errors.New("Claude command missing")
		}
		if _, err := exec.LookPath(def.Command); err != nil {
			return fmt.Errorf("Claude executable unavailable: %w", err)
		}
	}
	if !found {
		return errors.New("workspace Claude definition missing")
	}
	return nil
}

// CheckProjectCodexAdapter checks preconditions only. Each actual turn must
// still validate the app-server thread before sending any prompt.
func CheckProjectCodexAdapter(pool *agent.Pool, name string) error {
	return pool.CheckCodexRouterReady(name)
}

func (s *AppContext) ProjectCodexReadCapability(req kanban.ProjectDialogReadGrantRequest) (kanban.RouterReadCapability, error) {
	var empty kanban.RouterReadCapability
	if req.Adapter != "codex" || req.ContextKey != kanban.ProjectMainContextKey {
		return empty, errors.New("explicit codex project main adapter required")
	}
	if err := CheckProjectCodexAdapter(s.Agents, req.Adapter); err != nil {
		return empty, err
	}
	cfg, work, err := s.projectContextDirs(req.ProjectID, req.ContextKey)
	if err != nil {
		return empty, err
	}
	if err := s.checkProjectDirs(req.ProjectID, req.ContextKey, req.RootPath, cfg, work); err != nil {
		return empty, err
	}
	if err := checkCodexTempRoot(req.RootPath); err != nil {
		return empty, err
	}
	if err := checkProjectPolicy(routerAgentToolPolicy(kanban.DefaultRouterToolPolicy())); err != nil {
		return empty, err
	}
	// The adapter enforces these constraints before sending: it validates
	// the actual thread and independently filters provider requests/responses.
	return kanban.RouterReadCapability{Adapter: "codex", Verified: true, VerifiedAt: time.Now().UTC(),
		ToolPolicyEnforced: true, WorkingDirectoryIsolated: true,
		BuiltinToolsDisabled: true, ExternalToolsDisabled: true}, nil
}

// Codex creates its isolated process directory under os.TempDir.
func checkCodexTempRoot(root string) error {
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return errors.New("codex temporary directory unavailable")
	}
	project, err := filepath.EvalSymlinks(root)
	if err != nil || overlapsProjectRoot(project, temp) {
		return errors.New("codex temporary directory overlaps project root")
	}
	return nil
}

var errClaudeReadEvidenceMissing = errors.New("Claude SDK lacks live session evidence for permission callback, cwd, --tools and --strict-mcp-config")

// ProjectClaudeReadCapability 只做预检。SDK 的 initialize 不报告实际生效的
// 工具清单或权限模式；mcp_status 只报告连接。启动参数和测试对端的权限问答
// 都不能证明实机 CLI 在发送第一条提示前已落实隔离。
func (s *AppContext) ProjectClaudeReadCapability(req kanban.ProjectDialogReadGrantRequest) (kanban.RouterReadCapability, error) {
	var empty kanban.RouterReadCapability
	cfg, work, err := s.projectContextDirs(req.ProjectID, req.ContextKey)
	if err != nil {
		return empty, err
	}
	if err := s.checkProjectDirs(req.ProjectID, req.ContextKey, req.RootPath, cfg, work); err != nil {
		return empty, err
	}
	if err := checkProjectPolicy(routerAgentToolPolicy(kanban.DefaultRouterToolPolicy())); err != nil {
		return empty, err
	}
	return empty, errClaudeReadEvidenceMissing
}

// A grant from any source still needs adapter evidence at the dispatch
// boundary. Keep approved project actions and text-only turns on their
// existing paths; they must not be treated as read-tool grants.
func requireProjectReadSendEvidence(turn *kanban.ProjectContextTurn, adapter string, tools []kanban.RouterToolSpec) error {
	if turn.ContextKey != kanban.ProjectMainContextKey {
		return nil
	}
	for _, tool := range tools {
		if tool.Class == kanban.RouterToolRead && adapter != "codex" {
			return fmt.Errorf("%w: %w", kanban.ErrRouterReadCapabilityUnverified, errClaudeReadEvidenceMissing)
		}
	}
	return nil
}

func (s *AppContext) checkProjectDirs(project, key, root, cfg, work string) error {
	expectedCfg, expectedWork, err := s.projectContextPaths(project, key)
	if err != nil {
		return err
	}
	if project == "" || key == "" || cfg != expectedCfg || work != expectedWork || !filepath.IsAbs(root) {
		return errors.New("project working directory or config binding mismatch")
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("project root unavailable: %w", err)
	}
	for _, path := range []string{cfg, work} {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || !filepath.IsAbs(path) || real != path {
			return errors.New("project working directory or config path missing or redirected")
		}
		info, err := os.Stat(real)
		if err != nil || !info.IsDir() {
			return errors.New("isolated directory missing")
		}
		if overlapsProjectRoot(real, realRoot) || overlapsProjectRoot(realRoot, real) {
			return errors.New("working directory or config overlaps project root")
		}
	}
	return nil
}

func overlapsProjectRoot(a, b string) bool {
	rel, err := filepath.Rel(a, b)
	return err == nil && filepath.IsLocal(rel)
}

func checkProjectPolicy(p *types.ToolPolicy) error {
	want := kanban.DefaultRouterToolPolicy()
	if p == nil || !p.DenyByDefault || !slices.Equal(p.AllowedTools, want.AllowedTools) || !slices.Equal(p.DisallowedTools, want.DisallowedTools) {
		return errors.New("project tool policy missing or drifted")
	}
	if p.BuiltinTools == nil || *p.BuiltinTools != "" {
		return errors.New("builtin tools not disabled")
	}
	if p.Allows("Bash") || p.Allows("mcp__external__read") || !p.Allows(types.RouterToolPrefix+"router_read_file") {
		return errors.New("project tool policy not enforced")
	}
	return nil
}

func (s *AppContext) checkProjectSend(turn *kanban.ProjectContextTurn, req kanban.RouterAgentRequest, in *usecase.SendMessageInput) error {
	if req.Agent != in.Agent || !in.TurnScopedTools || turn.RootID != in.RootID {
		return errors.New("project adapter, root or turn binding changed")
	}
	switch in.Agent {
	case "claude":
		if err := CheckProjectClaudeAdapter(s.Agents, in.Agent); err != nil {
			return err
		}
	case "codex":
		if s.Kanban == nil || s.Kanban.RouterConfig().Agent != "codex" {
			return errors.New("workspace router adapter changed")
		}
		if err := CheckProjectCodexAdapter(s.Agents, in.Agent); err != nil {
			return err
		}
		for _, tool := range req.Tools {
			if tool.Class != kanban.RouterToolRead && !(tool.Name == "router_start_runflow" && tool.Class == kanban.RouterToolWrite && turn.HasPilotApprovalChannel()) {
				return errors.New("codex project read turn cannot include write tools")
			}
		}
	default:
		return errors.New("unsupported project adapter")
	}
	if err := checkProjectPolicy(in.ToolPolicy); err != nil {
		return err
	}
	if err := checkProjectTools(req.Tools, in.Tools); err != nil {
		return err
	}
	// 默认策略允许整个 Router 前缀；当轮只放行实际绑定的精确工具名。
	in.ToolPolicy.AllowedTools = nil
	for _, tool := range in.Tools {
		in.ToolPolicy.AllowedTools = append(in.ToolPolicy.AllowedTools, types.RouterToolPrefix+tool.Name)
	}
	root, err := s.GetRoot(in.RootID)
	if err != nil {
		return err
	}
	if err := s.checkProjectDirs(turn.ProjectID, turn.ContextKey, root.RootPath, in.ConfigDir, in.RuntimeRootPath); err != nil {
		return err
	}
	if in.Agent == "codex" {
		return checkCodexTempRoot(root.RootPath)
	}
	return nil
}

func checkProjectTools(specs []kanban.RouterToolSpec, tools []types.ToolSpec) error {
	if len(specs) != len(tools) {
		return errors.New("project tool handler missing")
	}
	seen := map[string]bool{}
	for i, t := range tools {
		if t.Handler == nil || specs[i].Handler == nil || t.Name != specs[i].Name || seen[t.Name] {
			return errors.New("project tool binding missing, duplicated or changed")
		}
		seen[t.Name] = true
		class := kanban.RouterToolRead
		switch t.Name {
		case "router_read_file", "router_read_log", "router_read_git_diff":
		case "router_start_runflow":
			class = kanban.RouterToolWrite
		default:
			return fmt.Errorf("tool %q outside project whitelist", t.Name)
		}
		if specs[i].Class != class {
			return fmt.Errorf("project tool %q class mismatch", t.Name)
		}
	}
	return nil
}
