package kanban

import (
	"context"
	"strings"
	"time"
)

// EnsureTaskMainSession 用首个可运行节点的实际会话建立任务主会话。已建立后
// 永不覆盖：节点显式选新会话、后续 Ensure 都不动主会话；只有 Router/Service
// 的显式变更（SetTaskMainSessionKey）才移动它。
func (s *TaskStore) EnsureTaskMainSession(ctx context.Context, taskID, sessionKey string) error {
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return nil
	}
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(task.MainSessionKey) != "" {
		return nil
	}
	task.MainSessionKey = key
	task.UpdatedAt = time.Now().UTC()
	return s.UpdateTask(ctx, task)
}
