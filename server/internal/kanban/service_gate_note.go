package kanban

import (
	"context"
	"log"
)

// dispatchQueuedGateNote 在审批这一轮成功收尾后，把仍留在队列里的留言派发出去。
//
// 审批附言现在由 ResolveWorkflowHumanGate 以任务对话留言入队（见 PostTaskMessage），
// 入队即调度，这里对它是幂等空操作。保留这条钩子是为了派发两类仍排队的内容：
// 迁移期存量任务落在 task_activities 上的排队留言（comment: 键），以及带 deferred
// 标记等 RunNow 的留言。DispatchQueuedUserActivity 自己按队列领取，重复调用幂等。
//
// 只认 StatusSuccess：失败/取消的回合没有“下一轮”，附言留在队列里不假装执行。
func (s *Service) dispatchQueuedGateNote(ctx context.Context, store *TaskStore, run *Runflow) {
	if s == nil || store == nil || run == nil {
		return
	}
	if ProjectStatusFromRun(run) != StatusSuccess {
		return
	}
	activitySvc, err := s.ActivityServiceForRoot(store.root.ID)
	if err != nil {
		log.Printf("[kanban/human-gate] note dispatch skipped task=%s err=%v", run.TaskID, err)
		return
	}
	if _, _, err := activitySvc.DispatchQueuedUserActivity(ctx, run.TaskID); err != nil {
		log.Printf("[kanban/human-gate] note dispatch failed task=%s err=%v", run.TaskID, err)
	}
}
