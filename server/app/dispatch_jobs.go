package app

import (
	"strings"

	"mindfs/internal/dispatch"
	"mindfs/server/internal/api"
	"mindfs/server/internal/dispatchjob"
	"mindfs/server/internal/fs"
)

// SetDispatchRemote 设定跨节点派发配置。必须在首个 workspace 构建前调用。
func (m *workspaceManager) SetDispatchRemote(enabled bool, nodeToken string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dispatchRemoteEnabled = enabled
	m.dispatchNodeToken = strings.TrimSpace(nodeToken)
}

func (m *workspaceManager) dispatchRemoteDefaults() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dispatchRemoteEnabled, m.dispatchNodeToken
}

// newDispatchJobs builds the per-account target-side job service. Root ids are
// account-scoped (ctx.Dirs is this workspace's registry), so the service must be
// built from the handler's own AppContext rather than a process-wide singleton.
func newDispatchJobs(ctx *api.AppContext) *dispatchjob.Service {
	var dirs *fs.Registry
	if ctx != nil {
		dirs = ctx.Dirs
	}
	rootPath := func(id string) (string, bool) {
		if dirs == nil {
			return "", false
		}
		info, ok := dirs.Get(id)
		if !ok {
			return "", false
		}
		return info.RootPath, true
	}
	return dispatchjob.NewService(dispatchjob.Options{
		RootPath: rootPath,
		Registry: dispatchRegistry(ctx),
	})
}

// dispatchRegistry builds the target-side adapters. The keys are agent names,
// not harnesses: every agent runs on the in-process Turn engine, and a node
// without a workspace has no registry and fails closed in dispatch.Execute.
func dispatchRegistry(ctx *api.AppContext) map[string]dispatch.Adapter {
	if ctx == nil || ctx.Dirs == nil {
		return nil
	}
	runner := &appTurnRunner{ctx: ctx}
	registry := make(map[string]dispatch.Adapter, len(dispatch.ManifestAgents()))
	for _, agent := range dispatch.ManifestAgents() {
		registry[agent] = &dispatch.TurnAdapter{Harness: agent, Runner: runner}
	}
	return registry
}
