package app

import (
	"os"
	"path/filepath"
	"strings"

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
		NodeName:     strings.TrimSpace(nodeName),
		NodeRole:     string(m.role),
		LoopbackAddr: strings.TrimSpace(listenAddr),
		CLIPath:      strings.TrimSpace(cliPath),
		SkillsDir:    strings.TrimSpace(skillsDir),
		Registry:     m.shared.callerRegistry,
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
