package kanban

import (
	"context"
	"errors"
)

// backfillRunflowStopped 给「已经停下、但投影没写完」的历史 Run 补投影。
//
// 与 projectRunflowStopped 的分工：那个只在本次启动刚把在飞行停成 recovery-pending
// 时跑；这里按未收口行反查所有历史 Run（含任务早已收尾/归档的），只补**缺失**
// 的键，绝不覆盖已有终态证据：
//   - 最新尝试行是终态 / pending（含 parked）→ 用行状态（recovery-pending 仍是
//     真在等答复的节点也保持 waiting_user，见「操作员完成时不冻结」）；
//   - 行还停在 queued/running（这一轮已经没人推进）→ cancelled；
//   - 从没跑过的节点 → cancelled（这一轮放弃了它们）；
//   - 已有投影的节点 → 原样保留。
//
// 投影补完再结算还挂在 running/pending 的回复活动：那是 #86 里转了十几个小时的
// 那一行。幂等 —— 投影齐了就不再写事件、活动已终态就不再改。
func (s *Service) backfillRunflowStopped(ctx context.Context, store *TaskStore, runID string) error {
	for attempt := 0; attempt < 3; attempt++ {
		run, err := store.RunflowByID(ctx, runID)
		if err != nil {
			return err
		}
		// 历史阶段任务迁移出来的 Run 不在这里补：它们的收尾走迁移语义。
		if len(run.Graph.Nodes) == 0 || run.TriggeredBy == WorkflowTriggeredByLegacyImport {
			return nil
		}
		runflowNodes, err := store.ListRunflowNodes(ctx, runID)
		if err != nil {
			return err
		}
		latest := workflowLatestTopLevelRunflowNodes(runflowNodes)
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		unknown := []string{}
		filled := []string{}
		frozen := []string{}
		for _, node := range run.Graph.Nodes {
			if row, ok := latest[node.ID]; ok && row.Status == RunflowNodePending && row.PendingReason == RunflowNodePendingReasonRecoveryRequired {
				unknown = append(unknown, node.ID)
			}
			if _, ok := run.NodeStates[node.ID]; ok {
				continue
			}
			status := RunflowNodeCancelled
			if row, ok := latest[node.ID]; ok && (workflowNodeStateSettled(row.Status) || row.Status == RunflowNodePending) {
				status = row.Status
				if status == RunflowNodePending {
					parkProjectionIfParked(run, row)
				}
			}
			run.NodeStates[node.ID] = status
			if status == RunflowNodeCancelled {
				frozen = append(frozen, node.ID)
			} else {
				filled = append(filled, node.ID)
			}
		}
		if len(filled)+len(frozen) > 0 {
			err := store.SaveRunflowWithEvent(ctx, run, RunflowEvent{
				Type: WorkflowEventNodeUnknown,
				Payload: map[string]any{
					"reason":          "startup_projection_backfill",
					"unknown_nodes":   unknown,
					"filled_nodes":    filled,
					"cancelled_nodes": frozen,
				},
			})
			if errors.Is(err, ErrRunConflict) {
				continue
			}
			if err != nil {
				return err
			}
		}
		s.settleWorkflowReplyUnknown(ctx, store, runID)
		return nil
	}
	return ErrRunConflict
}

// projectRunflowStopped 把「重启后彻底停下的一轮」补成完整投影。
//
// 投影只在节点终态时写，重启把 running 行标成 unknown 时投影还是空的（#86：
// 时间线 0 个节点），而下游从没 claim 过的节点会被当成「还会动」，Router 于是
// 永远被挡在「有活动执行」外面。unknown 行已经不在跑、也没人会再推进这一轮，
// 所以：
//   - unknown 行 → 投影 unknown（保留证据，不删 NodeOutputs）；
//   - 其余还没收尾的节点 → cancelled（这一轮放弃了它们；与取代时的冻结一致，
//     但 unknown 保持 unknown，不覆盖「副作用不明」这个事实）。
func (s *Service) projectRunflowStopped(ctx context.Context, store *TaskStore, runID string) error {
	for attempt := 0; attempt < 5; attempt++ {
		run, err := store.RunflowByID(ctx, runID)
		if err != nil {
			return err
		}
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		runflowNodes, err := store.ListRunflowNodes(ctx, runID)
		if err != nil {
			return err
		}
		unknown := make([]string, 0, len(runflowNodes))
		for _, nr := range runflowNodes {
			if nr.Status != RunflowNodePending || nr.PendingReason != RunflowNodePendingReasonRecoveryRequired {
				continue
			}
			run.NodeStates[nr.NodeID] = RunflowNodePending
			parkProjectionIfParked(run, nr)
			unknown = append(unknown, nr.NodeID)
		}
		if len(unknown) == 0 {
			return nil
		}
		frozen := make([]string, 0, len(run.Graph.Nodes))
		for _, node := range run.Graph.Nodes {
			if workflowNodeStateSettled(run.NodeStates[node.ID]) {
				continue
			}
			if run.NodeStates[node.ID] == RunflowNodePending {
				// recovery-pending 行保持 pending 投影（带 park 标记），不冻成
				// cancelled——它们是「待核实」，不是「已停掉」。
				continue
			}
			run.NodeStates[node.ID] = RunflowNodeCancelled
			frozen = append(frozen, node.ID)
		}
		err = store.SaveRunflowWithEvent(ctx, run, RunflowEvent{
			Type: WorkflowEventNodeUnknown,
			Payload: map[string]any{
				"reason":          "startup_ambiguous_side_effect",
				"unknown_nodes":   unknown,
				"cancelled_nodes": frozen,
			},
		})
		if errors.Is(err, ErrRunConflict) {
			continue
		}
		return err
	}
	return ErrRunConflict
}

// settleWorkflowReplyUnknown 结算挂在已停下那一轮上的回复活动。
//
// 回合的收尾写在 agent 那一侧，进程重启把它带走了：活动停在 running，前端一直
// 转圈（#86 实测 `act_bde1960c77dbe52e` 从 18:29 转到次日）。结果不明不等于成功，
// 所以结算成 cancelled 并留一句可读说明，让用户知道可以继续发消息重开一轮。
//
// 兼容（旧运行时，G-WTQ 已退役）：结构化启动的 Run 没有绑定回复行，这里对它们
// 是 no-op；Run 的恢复由 Run/节点状态承担。
func (s *Service) settleWorkflowReplyUnknown(ctx context.Context, store *TaskStore, runID string) {
	activities := NewActivityStore(store.db)
	activity, err := activities.ActivityByRunID(ctx, runID)
	if err != nil || activity == nil {
		return
	}
	if activity.Status != ActivityStatusRunning && activity.Status != ActivityStatusPending {
		return
	}
	summary := restartInterruptedReplySummary
	if err := activities.UpdateStatus(ctx, activity.ID, ActivityStatusCancelled, &summary); err != nil {
		return
	}
	if updated, loadErr := activities.Get(ctx, activity.ID); loadErr == nil {
		activity = updated
	}
	activity.Status = ActivityStatusCancelled
	activity.Summary = summary
	s.broadcastActivityUpdated(activity, activityStatusChanges(activity, ActivityStatusCancelled, summary))
	// 进度正文（"步骤 i/n"）属于运行中提示，这一轮已经结束，留着会被当成终态文案。
	_ = activities.ClearBody(ctx, activity.ID)
	activity.Body = ""
}
