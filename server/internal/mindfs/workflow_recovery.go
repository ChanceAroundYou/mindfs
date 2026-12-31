package mindfs

import (
	"context"
	"fmt"
	"log"
	"strings"
)

// workflowAttemptForReadyNode picks the node row a ready Agent node should
// execute. Normal first runs have no row yet (the unique row is claimed here);
// recovery/retry rows are already persisted as pending and must be executed
// instead of pretending the node was never claimed.
func (s *Service) workflowAttemptForReadyNode(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode) (RunflowNode, error) {
	runs, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return RunflowNode{}, err
	}
	var latest RunflowNode
	for _, nr := range runs {
		if nr.NodeID != node.ID || nr.LoopPath != "" {
			continue
		}
		if latest.ID == "" {
			latest = nr
		}
	}
	if latest.ID == "" {
		return workflowTopLevelNode(run, node), nil
	}
	if latest.Status == RunflowNodeSkipped {
		if err := checkNodeResumePath(run, node.ID); err != nil {
			return RunflowNode{}, err
		}
		changed, err := store.transitionRunflowNode(ctx, latest, []string{RunflowNodeSkipped}, RunflowNodePending, "", WorkflowEventNodeRequeued, map[string]any{"reason": "route_selected"}, true)
		if err != nil {
			return RunflowNode{}, err
		}
		if !changed {
			return RunflowNode{}, ErrRunConflict
		}
		latest, err = store.RunflowNodeByID(ctx, latest.ID)
		if err != nil {
			return RunflowNode{}, err
		}
	}
	if latest.Status == RunflowNodePending && latest.Input == nil {
		latest.Input = map[string]any{"prompt": node.Params["prompt"]}
	}
	return latest, nil
}

// workflowNodeAgentDoneOutput 读取 RunflowNode 的持久 agent-done 证据。有这条事件
// 表示外部回合已经返回，重启时只允许续做 merge/收尾，绝不能再次调用 agent。
func (s *Service) workflowNodeAgentDoneOutput(ctx context.Context, store *TaskStore, nr RunflowNode) (map[string]any, bool, error) {
	events, err := store.ListRunflowEvents(ctx, nr.RunID)
	if err != nil {
		return nil, false, err
	}
	var payload map[string]any
	found := false
	for _, ev := range events {
		if ev.Type == WorkflowEventNodeAgentDone && ev.RunflowNodeID == nr.ID {
			if _, tagged := ev.Payload["binding_version"]; tagged && !matchesRecoveredResult(ev, nr) {
				continue
			}
			// 旧事件没有代次，只能证明首次执行已返回。
			raw, present := ev.Payload["execution_gen"]
			gen, valid := toInt(raw)
			if (present && !valid) || int64(gen) != nr.ExecutionGen {
				continue
			}
			payload = ev.Payload
			found = true
		}
	}
	if !found {
		return nil, false, nil
	}
	output, _ := payload["output"].(map[string]any)
	return output, true, nil
}

// resumeWorkflowNodeMergeAfterRestart 完成「agent 已返回、merge 尚未收尾」的
// RunflowNode：merge 自身幂等（已合过不会产生第二个合并提交），冲突/脏主树转
// waiting_user，其它 merge 失败转 unknown 保留现场。此路径永远不调用 agent。
func (s *Service) resumeWorkflowNodeMergeAfterRestart(ctx context.Context, store *TaskStore, runID string, nr RunflowNode, output map[string]any) (bool, error) {
	return s.resumeRecoveredMerge(ctx, store, runID, nr, output, nil)
}

func (s *Service) resumeRecoveredMerge(ctx context.Context, store *TaskStore, runID string, nr RunflowNode, output map[string]any, watch *recoveredExecution) (bool, error) {
	run, err := store.RunflowByID(ctx, runID)
	if err != nil {
		return false, err
	}
	// loop 内部节点不在顶层 Graph.Nodes 里，必须用递归查找，否则重启恢复
	// 会在查不到节点时中断整个 root 的对账。
	node, ok := workflowNodeByID(run.Graph, nr.NodeID)
	if !ok {
		return false, fmt.Errorf("workflow run %s has no node %q for node run %s", runID, nr.NodeID, nr.ID)
	}
	if output == nil {
		output = map[string]any{}
	}
	output["resumed_after_restart"] = true

	// 与取消路径共用收尾锁，但**不能握着它等主 checkout gate**：另一个写者
	// 可能正在跑长回合，握着收尾锁等会让操作员取消无限期阻塞。先在锁外解析
	// 并取得 gate，再锁内重读状态；取消若已赢，直接放弃 merge。
	plan, hasMerge, prepErr := s.prepareWorkflowNodeMerge(ctx, store, run, nr)
	releaseGate := func() {}
	if prepErr == nil {
		releaseGate, prepErr = s.acquireWorkflowMergeGate(ctx, plan, hasMerge)
	}
	if prepErr != nil {
		releaseGate()
		if workflowDriverStopped(prepErr) {
			// 启动对账被取消（进程停机）：不写终态、不重排，让下一次启动
			// 继续依据 agent-done 证据续 merge。
			return true, prepErr
		}
		output["worktree_error"] = prepErr.Error()
		// merge 失败不再产生 unknown/waiting_user：行落 pending。副作用不明的
		// 归 recovery_required（复核按会话证据裁决）；需要用户裁定的归
		// awaiting_user + park 标记（与 executor 轮内口径一致）。
		nr.PendingReason = RunflowNodePendingReasonRecoveryRequired
		output = parkRunflowOutput(output, "recovery_required")
		status, eventType := RunflowNodePending, WorkflowEventNodeUnknown
		if workflowNeedsUserMergeError(prepErr) {
			eventType = WorkflowEventNodeBlocked
			nr.PendingReason = RunflowNodePendingReasonAwaitingUser
			output = parkRunflowOutput(output, "awaiting_merge")
		}
		_, err := s.finishWorkflowNodeAttempt(ctx, store, run, node, nr, status, eventType, output, prepErr.Error())
		return true, err
	}

	unlock := s.lockWorkflowNodeFinish(nr.ID)
	fresh, err := store.RunflowNodeByID(ctx, nr.ID)
	if err != nil {
		unlock()
		releaseGate()
		return false, err
	}
	if fresh.Status != RunflowNodeRunning || fresh.ExecutionGen != nr.ExecutionGen ||
		fresh.BindingVersion != nr.BindingVersion || fresh.SessionKey != nr.SessionKey {
		unlock()
		releaseGate()
		return false, nil
	}
	if watch != nil {
		if ready, err := s.liveRecoveryReady(ctx, store, *watch); err != nil || !ready {
			unlock()
			releaseGate()
			return false, err
		}
	}
	nr = fresh

	var res WorkflowNodeWorktreeResult
	var mergeErr error
	if hasMerge {
		res, mergeErr = s.executeWorkflowNodeMerge(ctx, plan)
	}
	if worktree := workflowWorktreeOutput(res); worktree != nil {
		output["worktree"] = worktree
	}
	if mergeErr != nil {
		unlock()
		releaseGate()
		output["worktree_error"] = mergeErr.Error()
		// merge 失败不再产生 unknown/waiting_user：行落 pending。副作用不明的
		// 归 recovery_required（复核按会话证据裁决）；需要用户裁定的归
		// awaiting_user + park 标记（与 executor 轮内口径一致）。
		nr.PendingReason = RunflowNodePendingReasonRecoveryRequired
		output = parkRunflowOutput(output, "recovery_required")
		status, eventType := RunflowNodePending, WorkflowEventNodeUnknown
		if workflowNeedsUserMergeError(mergeErr) {
			eventType = WorkflowEventNodeBlocked
			nr.PendingReason = RunflowNodePendingReasonAwaitingUser
			output = parkRunflowOutput(output, "awaiting_merge")
		}
		_, err := s.finishWorkflowNodeAttempt(ctx, store, run, node, nr, status, eventType, output, mergeErr.Error())
		return true, err
	}
	finished, err := s.persistWorkflowNodeTerminal(ctx, store, nr, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, output, "restart: agent done, merge resumed")
	unlock()
	releaseGate()
	if err != nil {
		return true, err
	}
	_, err = s.finalizeWorkflowNodeTerminal(ctx, store, run, node, finished, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, output, "restart: agent done, merge resumed")
	return true, err
}

// Explicit continuation clears the previous result and timestamps, but may
// keep the worker session. Older blocked/silent rows have no pending reason.
func workflowNodeUnsent(n RunflowNode) bool {
	return !legacyAutoRestored(n) && n.Status == RunflowNodePending && n.PendingReason == "" && n.StartedAt.IsZero() &&
		n.FinishedAt.IsZero() && !workflowNodeParked(n.Output)
}

// recoverRunflowsOnStartup applies D8/D9 to persisted RunflowNodes:
//   - pending-not-sent is safe to resume;
//   - running without a bound session cannot have sent a turn yet → safe;
//   - a bound session can already have external effects. Session availability
//     cannot prove that a new turn is safe, even when the workspace is unchanged.
func (s *Service) recoverRunflowsOnStartup(ctx context.Context, rootID string, store *TaskStore, _ SessionStateProbe) (RecoveryPlan, error) {
	plan := RecoveryPlan{}
	if err := ensureOrdinarySchema(ctx, store); err != nil {
		return plan, err
	}
	if err := ensurePermitSchema(ctx, store); err != nil {
		return plan, err
	}
	rows, err := store.db.QueryContext(ctx,
		`SELECT e.task_id, e.runflow_id, t.status FROM task_execution_engines e
		 JOIN tasks t ON t.id=e.task_id
		 JOIN runflows r ON r.id=e.runflow_id
		 WHERE e.engine=? AND e.runflow_id<>'' AND r.triggered_by<>?
 ORDER BY e.task_id`,
		EngineWorkflow, WorkflowTriggeredByLegacyImport)
	if err != nil {
		return plan, err
	}
	defer rows.Close()
	type bound struct{ taskID, runID, status string }
	var bounds []bound
	for rows.Next() {
		var b bound
		if err := rows.Scan(&b.taskID, &b.runID, &b.status); err != nil {
			return plan, err
		}
		bounds = append(bounds, b)
	}
	if err := rows.Err(); err != nil {
		return plan, err
	}
	// 本轮真正还会动的 Run：被重排/续合并（wake）或有 open 行的。它们的回复
	// 活动属于正在继续的一轮，历史回填绝不能结算。
	liveRuns := map[string]bool{}
	for _, b := range bounds {
		held, err := s.recoverUnhandedOrdinaryPermit(ctx, store, b.taskID, b.runID)
		if err != nil {
			return plan, err
		}
		if held {
			plan.NeedsUser = true
			continue
		}
		// A sealed terminal decision with unsettled evidence must not be resumed.
		// It is left for reconciliation rather than replaying a stale attempt.
		if !isTerminalStatus(b.status) {
			var sealed bool
			if err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stop_scopes WHERE task_id=? AND terminal=1 AND state IN ('sealed','confirmed'))`, b.taskID).Scan(&sealed); err != nil {
				return plan, err
			}
			if sealed {
				continue
			}
		}
		if isTerminalStatus(b.status) {
			// 终态任务不会再被驱动：残留的 open 行没有收口方。至少把它们停成
			// recovery-pending 并留事件，让投影回填/审计能看到「这一行没有结论」。
			open, err := store.ListOpenRunflowNodes(ctx, b.runID)
			if err != nil {
				return plan, err
			}
			for _, nr := range open {
				// 等用户答复/审批的行保留诊断原因：终态任务上它没有收口方，
				// 但事实是已知的，不改成 recovery-pending。
				if nr.Status == RunflowNodePending && (workflowNodeAwaitingUser(nr.PendingReason) || workflowNodeParked(nr.Output)) {
					continue
				}
				// 已经停成 recovery-pending 的行：目标状态已达成。旧的 unknown
				// 不在 open 集合里所以天然幂等；收敛后 pending+parked 仍算 open，
				// 不跳过就会每次启动多写一条 node_unknown 事件。
				if nr.Status == RunflowNodePending && nr.PendingReason == RunflowNodePendingReasonRecoveryRequired {
					continue
				}
				changed, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "startup_terminal_task_open_node")
				if err != nil {
					return plan, err
				}
				if changed {
					plan.UnknownTaskIDs = append(plan.UnknownTaskIDs, nr.ID)
				}
			}
			continue
		}
		open, err := store.ListOpenRunflowNodes(ctx, b.runID)
		if err != nil {
			return plan, err
		}
		// 已派发的执行由本进程原 driver 收尾。未绑定的启动行仍可在写入时核实未派发。
		s.mu.Lock()
		driving := s.workflowDrives[workflowDriveKey(rootID, b.taskID)] != nil
		s.mu.Unlock()
		if driving && len(open) == 0 {
			liveRuns[b.runID] = true
			continue
		}
		resumedBefore, unknownBefore := len(plan.ResumeRunflowNodeIDs), len(plan.UnknownTaskIDs)
		wake := false
		for _, nr := range open {
			if driving && nr.Status == RunflowNodeRunning && nr.SessionKey != "" {
				continue
			}
			// agent-done 证据优先于所有「副作用不明」判断：回合已经返回，重启
			// 只许续 merge，不许把同一个回合再发一遍。
			if nr.Status == RunflowNodeRunning && strings.TrimSpace(nr.WorktreeID) != "" {
				output, recorded, err := s.workflowNodeAgentDoneOutput(ctx, store, nr)
				if err != nil {
					return plan, err
				}
				if recorded {
					resumed, err := s.resumeWorkflowNodeMergeAfterRestart(ctx, store, b.runID, nr, output)
					if err != nil {
						return plan, err
					}
					if resumed {
						plan.ResumeRunflowNodeIDs = append(plan.ResumeRunflowNodeIDs, nr.ID)
						// merge 收尾把 RunflowNode 推进到终态，但启动恢复里没有正在
						// 自循环的 driver。不唤醒的话，下游节点会永远停在未开始。
						wake = true
					}
					continue
				}
			}
			reason := ""
			switch {
			case legacyAutoRestored(nr):
				run, err := store.RunflowByID(ctx, b.runID)
				if err != nil {
					return plan, err
				}
				changed, err := s.parkLegacyRestore(ctx, store, run, nr)
				if err != nil {
					return plan, err
				}
				if changed {
					plan.NeedsUser = true
				}
				continue
			case workflowNodeUnsent(nr):
				// An unsent project instruction is already durable; requeueing would
				// change its generation and invalidate the correction binding.
				if _, correction := nr.Input["project_correction"]; correction || nr.Input["user_answer_activity_id"] == routerNodeAnswerPrefix+"project-repair" {
					if b.status == StatusRunning {
						wake = true
						plan.ResumeRunflowNodeIDs = append(plan.ResumeRunflowNodeIDs, nr.ID)
					}
					continue
				}
				reason = "startup_pending_not_sent"
			case nr.Status == RunflowNodePending:
				// The process can exit after committing the worker result but before
				// projecting it. A sibling wake must still see the parked node.
				if nr.LoopPath == "" && nr.PendingReason == "" && workflowNodeParked(nr.Output) {
					run, err := store.RunflowByID(ctx, b.runID)
					if err != nil {
						return plan, err
					}
					if !workflowNodeParked(run.NodeOutputs[nr.NodeID]) {
						if _, err := s.saveWorkflowNodeProjection(ctx, store, run, nr, nr.Status, nr.Output); err != nil {
							return plan, err
						}
					}
				}
				continue
			case nr.Status == RunflowNodeRunning && nr.Output["startup_interrupted"] == true:
				// 收尾权已接回但进程再次中断，没有持久结果时仍停住，不能重发。
				break
			case nr.Status == RunflowNodeRunning && strings.TrimSpace(nr.SessionKey) == "":
				reason = "startup_started_without_session"
			case nr.Status == RunflowNodeRunning:
				live, ok := s.sessionLiveState(nr.SessionKey)
				if ok && live.Active || s.sessionRunning(nr.SessionKey) {
					s.watchRecoveredExecution(rootID, b.taskID, nr)
					continue
				}
				// 继续同一会话也会新发 prompt。没有原回调或持久结果时，按未知副作用停放。
			}
			if reason != "" {
				changed, err := store.RequeueRunflowNode(ctx, nr, reason)
				if err != nil {
					return plan, err
				}
				if changed {
					if nr.LoopPath == "" {
						if err := s.resetWorkflowNodeProjection(ctx, store, b.runID, nr.NodeID); err != nil {
							return plan, err
						}
					}
					if b.status == StatusRunning || !unboundProjectCorrection(nr, reason) {
						plan.ResumeRunflowNodeIDs = append(plan.ResumeRunflowNodeIDs, nr.ID)
						wake = true
					}
				}
				continue
			}
			// Running with a session the probe cannot vouch for (or no probe at
			// all): never replay the side effect. Park the row as recovery-required
			// evidence for the router to adjudicate.
			changed, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "startup_ambiguous_side_effect")
			if err != nil {
				return plan, err
			}
			if changed {
				plan.UnknownTaskIDs = append(plan.UnknownTaskIDs, nr.ID)
				plan.NeedsUser = true
				_ = store.UpdateTaskStatus(ctx, b.taskID, StatusPending, false)
			}
		}
		// 取消类补口（W1 T4）：整轮取消写到一半 → 按账本重放收尾；只取消了一个
		// 节点 → 唤醒 driver 让下游继续。见 workflow_recovery_router_cancel.go。
		if !wake && len(open) == 0 {
			cancelWake, err := s.reconcileRouterCancelledRun(ctx, store, b.taskID, b.runID, b.status)
			if err != nil {
				log.Printf("[mindfs/recover] router cancel reconcile failed root=%s task=%s err=%v", rootID, b.taskID, err)
			} else if cancelWake {
				wake = true
			}
		}
		if len(open) > 0 || wake {
			liveRuns[b.runID] = true
		}
		if len(open) > 0 {
			// 这一轮已经彻底停下（没有节点被重排）：补齐半写的投影并结算回复活动，
			// 否则时间线永远 0 个节点、回复永远转圈（#86）。
			if len(plan.UnknownTaskIDs) > unknownBefore && !wake {
				if err := s.projectRunflowStopped(ctx, store, b.runID); err != nil {
					return plan, err
				}
			}
			if len(plan.UnknownTaskIDs) > unknownBefore && !wake {
				s.settleWorkflowReplyUnknown(ctx, store, b.runID)
			}
			// 启动对账也是一次权威状态落库：把「这个 Run 重启后被怎么处理」记成
			// 一条 startup_reconcile，供 Router 在下一个回合看到。InstanceKey 是
			// RunID，重复启动不会重复产事件。
			if err := s.emitStartupReconcileRouterEvent(ctx, store, b.runID,
				map[string]any{
					"open_node_runs": len(open),
					"resumed":        len(plan.ResumeRunflowNodeIDs) - resumedBefore,
					"unknown":        len(plan.UnknownTaskIDs) - unknownBefore,
				}); err != nil {
				log.Printf("[mindfs/recover] router event failed root=%s run=%s err=%v", rootID, b.runID, err)
			}
		}
		// 升级前留下的末端 human_gate 停在 pending（awaiting_approval），没有
		// running 行，上面的对账看不到它。必须唤醒 driver，让兼容收尾把它放行；
		// 否则任务会卡在一张永远没人需要批的审批卡上。
		if !wake {
			if run, err := store.RunflowByID(ctx, b.runID); err == nil && hasParkedTerminalHumanGate(run) {
				wake = true
			}
		}
		if wake {
			if err := s.WakeRunflow(ctx, rootID, b.taskID, "startup_reconcile"); err != nil {
				log.Printf("[mindfs/recover] workflow wake failed root=%s task=%s err=%v", rootID, b.taskID, err)
			}
		}
	}
	// 历史回填（用户裁定 2026-11-20）：上面那圈只看得到 running/pending 行，还要求
	// 任务未终态。#86 那种「已经停下、任务后来还收尾/归档了」的 Run 永远扫不到，
	// 投影停在 0 个节点、回复一直转圈。按未收口行反查所有 Run，补缺失的投影键
	// 并结算陈旧的回复活动；正在继续的那一轮（liveRuns）不碰。
	unknownRunIDs, err := store.ListRunflowIDsWithUnresolvedNodes(ctx)
	if err != nil {
		return plan, err
	}
	for _, runID := range unknownRunIDs {
		if liveRuns[runID] {
			continue
		}
		if err := s.backfillRunflowStopped(ctx, store, runID); err != nil {
			log.Printf("[mindfs/recover] projection backfill failed root=%s run=%s err=%v", rootID, runID, err)
		}
	}
	return plan, nil
}
