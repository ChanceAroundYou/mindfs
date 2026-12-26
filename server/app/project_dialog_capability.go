package app

import (
	"context"
	"fmt"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/api"
	"mindfs/server/internal/kanban"
)

// 按工作区读取池的当前定义。旧全局替身仅供替换了 RouterAgent 的测试使用。
type workspaceClaudeCapability struct {
	pool    *agent.Pool
	service *kanban.Service
	test    bool
}

func (w workspaceClaudeCapability) resolve(ctx context.Context, req kanban.ProjectDialogReadGrantRequest) (kanban.RouterReadCapability, error) {
	var empty kanban.RouterReadCapability
	if req.Adapter != "claude" && req.Adapter != "codex" {
		return empty, fmt.Errorf("unsupported adapter %q", req.Adapter)
	}
	if w.test {
		if stub := currentProjectDialogReadCapabilityProvider(); stub != nil {
			return stub.ProjectDialogReadCapability(ctx, req.Adapter)
		}
		return empty, fmt.Errorf("test router has no capability provider")
	}
	if req.Adapter == "claude" {
		if err := api.CheckProjectClaudeAdapter(w.pool, req.Adapter); err != nil {
			return empty, err
		}
	} else {
		if err := api.CheckProjectCodexAdapter(w.pool, req.Adapter); err != nil {
			return empty, err
		}
	}
	if w.service == nil || w.service.ProjectRouterConfig(req.Ref).Agent != req.Adapter {
		return empty, fmt.Errorf("workspace router agent missing or changed")
	}
	ws, ok := w.service.Roots.(*api.AppContext)
	if !ok || ws.Agents != w.pool {
		return empty, fmt.Errorf("workspace router pool binding unavailable")
	}
	if req.Adapter == "codex" {
		return ws.ProjectCodexReadCapability(req)
	}
	return ws.ProbeProjectClaudeRead(ctx, req)
}
