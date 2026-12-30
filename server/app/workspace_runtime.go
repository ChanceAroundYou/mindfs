package app

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/config"
)

// applyRuntimeContext hands this account's node-level runtime context to its
// AppContext and configures the process-wide agent pool with the same node env.
// The CLI path is the running executable; the skills dir follows the install
// prefix.
func (m *workspaceManager) applyRuntimeContext(ctx *api.AppContext, userID, nodeName, listenAddr string) {
	if ctx == nil {
		return
	}
	cliPath, _ := os.Executable()
	skillsDir := ""
	if installDir, err := config.MindFSInstallDir(); err == nil {
		skillsDir = filepath.Join(installDir, "skills")
	}
	cfg := usecase.RuntimeContextConfig{
		NodeName:      strings.TrimSpace(nodeName),
		NodeRole:      string(m.role),
		LoopbackAddr:  strings.TrimSpace(listenAddr),
		CLIPath:       strings.TrimSpace(cliPath),
		SkillsDir:     strings.TrimSpace(skillsDir),
		Registry:      m.shared.callerRegistry,
		RuntimeOwners: ctx,
	}
	if cfg.Registry != nil {
		cfg.Channels = cfg.Registry.Channels
	}
	ctx.SetRuntimeContext(cfg, userID)
	if ctx.Agents != nil {
		ctx.Agents.SetManagedEnv(managedAgentEnv(cfg))
	}
}

// managedAgentEnv is the node facts every agent child shares. The caller token
// is deliberately absent: it is session-scoped and only the pool injects it
// into Claude's per-session processes.
func managedAgentEnv(cfg usecase.RuntimeContextConfig) map[string]string {
	env := map[string]string{"MINDFS_MANAGED": "1"}
	if cfg.NodeName != "" {
		env["MINDFS_NODE"] = cfg.NodeName
	}
	if cfg.LoopbackAddr != "" {
		env["MINDFS_ADDR"] = cfg.LoopbackAddr
	}
	if cfg.CLIPath != "" {
		env["MINDFS_CLI"] = cfg.CLIPath
	}
	if cfg.SkillsDir != "" {
		env["MINDFS_SKILLS_DIR"] = cfg.SkillsDir
	}
	return env
}

// sessionWorkspaces 仅接入验证过进程身份的本机会话通道。worker 从用户名派生
// 工作区 ID，运行时拿到的已经是派生后的 ID，不能再当用户名派生一次。
// 与普通请求分开缓存，避免同名用户命中受管通道的工作区。
type sessionWorkspaces struct{ *workspaceManager }

func (m sessionWorkspaces) Workspace(id string) (*api.AppContext, error) {
	if !m.Role().IsWorker() || id == m.PrimaryUserID() {
		return m.workspaceManager.Workspace(id)
	}
	m.mu.Lock()
	_, exists := m.entries[id]
	m.mu.Unlock()
	if !exists || id == "" {
		return nil, api.ErrUnknownUser
	}
	return m.workspaceByID(id)
}

func (m *workspaceManager) workspaceByID(id string) (*api.AppContext, error) {
	m.mu.Lock()
	entry, ok := m.entries[id]
	if !ok {
		entry = &workspaceEntry{}
		m.entries[id] = entry
	}
	m.mu.Unlock()

	entry.once.Do(func() {
		entry.value, entry.err = m.build(id)
	})
	return entry.value, entry.err
}

// 仅对 worker 区分外部用户名与受管通道 ID 的查找。两条路径解析到同一
// AppContext 时复用 handler，审批恢复和执行许可账本都只能初始化一次。
func (m *workspaceManager) httpRoutes(version string) (*api.ScopedRouter, *api.ScopedRouter) {
	build := func(ctx *api.AppContext) http.Handler {
		handler := m.NewHTTPHandler(ctx, version)
		wireApprovalLedger(ctx, handler)
		return handler.Routes()
	}
	if !m.Role().IsWorker() {
		router := api.NewScopedRouter(m, build)
		return router, router
	}
	var handlers sync.Map
	shared := func(ctx *api.AppContext) http.Handler {
		once, _ := handlers.LoadOrStore(ctx, sync.OnceValue(func() http.Handler { return build(ctx) }))
		return once.(func() http.Handler)()
	}
	return api.NewScopedRouter(m, shared), api.NewScopedRouter(sessionWorkspaces{m}, shared)
}
