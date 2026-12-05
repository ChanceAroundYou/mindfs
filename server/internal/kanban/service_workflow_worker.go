package kanban

import (
	"context"
	"strings"
)

// LatestWorkflowWorkerSession 暴露「最近一轮 workflow 的 Agent 节点会话」。
//
// 给 message_agent / 直连续聊用：默认回到最近干过活的节点会话与它的 worktree，
// 而不是任务主会话。任务还没有带会话的节点时返回 ok=false，调用方回落。
func (s *Service) LatestWorkflowWorkerSession(ctx context.Context, rootID, taskID string) (sessionKey, worktreePath string, ok bool, err error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return "", "", false, err
	}
	node, ok, err := store.LatestWorkflowWorkerSession(ctx, strings.TrimSpace(taskID))
	if err != nil || !ok {
		return "", "", false, err
	}
	return node.SessionKey, strings.TrimSpace(node.WorktreePath), true, nil
}
