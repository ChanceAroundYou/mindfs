package session

import (
	"strings"

	"mindfs/server/internal/gitview"
)

// RuntimeRootPath 返回会话此刻真正干活的目录。
//
// 来源按优先级：显式钉住的 WorkDir；仍归属工作树的 RelatedWorktree.Path。后者分两种：
//   - 绑了任务 / 来源是 worktree 的会话无条件采信，路径不存在也返回 —— 巡检据此报
//     「目录已删」，这是修复入口的前提；
//   - 普通聊天会话只在 RelatedWorktree.Path 仍是活的 linked worktree 时采信。watcher
//     只因会话在该目录写文件才记录关系，而主 checkout 或普通目录不构成「在那里干活」。
//     不认活工作树会出现自相矛盾的状态：面板顶部说主 checkout，列表里又把该会话列为
//     这个工作树的占用者。
//
// api 的巡检与 usecase 的 repoint 必须用同一份判据：两边各写一份时，巡检说「目录已删」
// 而 repoint 说「还在原地」，用户看到的是修不动的会话。
func RuntimeRootPath(s *Session) string {
	if s == nil {
		return ""
	}
	if dir := strings.TrimSpace(s.WorkDir); dir != "" {
		return dir
	}
	if s.RelatedWorktree == nil {
		return ""
	}
	path := strings.TrimSpace(s.RelatedWorktree.Path)
	if strings.TrimSpace(s.TaskID) != "" || strings.TrimSpace(s.Source) == "worktree" {
		return path
	}
	if path == "" {
		return ""
	}
	if live, err := gitview.IsWorktree(path); err == nil && live {
		return path
	}
	return ""
}
