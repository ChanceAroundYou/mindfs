package app

import (
	"strings"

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
func newDispatchJobs(ctx *api.AppContext, baseURL, localToken string) *dispatchjob.Service {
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
		MindFSBaseURL: baseURL,
		MindFSToken:   localToken,
		CallerToken:   localToken,
		RootPath:      rootPath,
	})
}
