package usecase

import (
	"context"
	"strings"

	"mindfs/server/internal/kanban"
)

// KanbanHandoffWaitSource 把 4a 的持久等待按逻辑责任 OwnerRef 暴露给交接包。
// 查询不带 SessionKey：换绑后旧线程不可达时，等待仍归属原责任，不随线程丢失。
type KanbanHandoffWaitSource struct {
	Store *kanban.TaskStore
}

func (k KanbanHandoffWaitSource) ListActiveWaits(ctx context.Context, rootID, ownerRef string) (HandoffWaitResult, error) {
	if k.Store == nil {
		return HandoffWaitResult{Available: false, Detail: "kanban wait store not configured"}, nil
	}
	waits, err := k.Store.ProjectWait().ListWaits(ctx, kanban.ProjectWaitListFilter{
		RootID:   strings.TrimSpace(rootID),
		OwnerRef: strings.TrimSpace(ownerRef),
		Status:   kanban.ProjectWaitStatusWaiting,
	})
	if err != nil {
		return HandoffWaitResult{}, err
	}
	res := HandoffWaitResult{Available: true}
	for _, wait := range waits {
		res.Waits = append(res.Waits, HandoffWait{
			WaitID: wait.WaitID, OwnerRef: wait.OwnerRef, RunID: wait.RunID,
			Status: string(wait.Status), Paused: wait.Paused,
		})
	}
	return res, nil
}
