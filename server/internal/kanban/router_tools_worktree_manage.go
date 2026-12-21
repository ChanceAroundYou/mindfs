package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 目标工具面（计划 24.3）的「资源」两件套：inspect_worktree 读工作区事实，
// manage_worktree 做当前唯一允许的管理操作（重建被删的 worktree）。
// 拆解收尾仍走 router_finish_worktree（带审批），不在这里。

// inspectWorktreeTool 报任务工作区的当前事实。brief 只有 worktree_present 这个
// 落库旗标，可能滞后于磁盘；这里现查目录，让「该重建还是该收尾」有真凭据。
func (e *routerToolEnv) inspectWorktreeTool() RouterToolSpec {
	return RouterToolSpec{
		Name:    "router_inspect_worktree",
		Object:  RouterToolTask,
		Action:  "inspect_worktree",
		Description: "查看任务工作区的当前事实：是否启用 worktree、目录此刻是否还在、分支名。" +
			"目录不在时用 router_manage_worktree 重建；要拆解收尾用 router_finish_worktree。",
		Class:       RouterToolRead,
		InputSchema: objectSchema(map[string]any{}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			if e.brief == nil || e.store == nil {
				return "", errors.New("inspect_worktree: 本回合没有任务上下文")
			}
			task, err := e.store.GetTask(ctx, e.brief.Task.ID)
			if err != nil {
				return "", fmt.Errorf("inspect_worktree: %w", err)
			}
			out := map[string]any{
				"task_id":         task.ID,
				"create_worktree": task.CreateWorktree,
				"worktree":        nil,
			}
			if path := strings.TrimSpace(task.WorktreePath); path != "" {
				out["worktree"] = map[string]any{
					"path":    path,
					"branch":  task.WorktreeBranch,
					"present": worktreeDirUsable(path),
				}
			}
			return marshalRouterToolJSON(out)
		},
	}
}

// manageWorktreeTool 重建任务工作区：目录被删（inspect_worktree 报 present=false）
// 时按任务登记的分支重建。权限边界由来源保证 —— RootID / TaskID 取自 brief 里
// 这个任务自己，工具参数没有任何路径或任务 id 可注入；操作本身幂等
// （RebuildTaskWorktree：目录还在时直接返回现状），重放安全。失败原因落在任务
// 卡片上（AuxFlags.SessionError），这里随结果一并报出。
func (e *routerToolEnv) manageWorktreeTool() RouterToolSpec {
	return RouterToolSpec{
		Name:    "router_manage_worktree",
		Object:  RouterToolTask,
		Action:  "manage_worktree",
		Description: "管理任务工作区。当前唯一的管理操作是重建：worktree 目录被删（inspect_worktree 报 present=false）" +
			"时按任务登记的分支重建；重建幂等，目录还在时直接返回现状。拆解收尾不走这里，走 router_finish_worktree（带审批）。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			if e.brief == nil || e.service == nil {
				return "", errors.New("manage_worktree: 本回合没有任务上下文")
			}
			detail, err := e.service.RebuildTaskWorktree(ctx, MoveInput{
				RootID: e.brief.Task.RootID,
				TaskID: e.brief.Task.ID,
			})
			if err != nil {
				return "", fmt.Errorf("manage_worktree: %w", err)
			}
			path := strings.TrimSpace(detail.Task.WorktreePath)
			present := path != "" && worktreeDirUsable(path)
			out := map[string]any{
				"task_id":     detail.Task.ID,
				"task_status": detail.Task.Status,
				"worktree": map[string]any{
					"path":    path,
					"branch":  detail.Task.WorktreeBranch,
					"present": present,
				},
			}
			if !present {
				if reason := strings.TrimSpace(detail.Task.AuxFlags.SessionError); reason != "" {
					out["rebuild_error"] = reason
				}
			}
			return marshalRouterToolJSON(out)
		},
	}
}