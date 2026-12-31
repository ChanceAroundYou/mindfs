package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// RunWorkflowNodeAttempt executes one claimed Agent RunflowNode end to end:
// claim → running(+ledger) → session bind(+ledger) → external turn → terminal
// (+ledger) → task projection + correlated activity.
//
// The runner is never called before the claim/start transaction commits, and a
// lost claim returns the persisted row without dispatching a second turn.
func (s *Service) RunWorkflowNodeAttempt(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode) (RunflowNode, error) {
	if s == nil || store == nil || run == nil {
		return RunflowNode{}, errors.New("workflow service, store and run required")
	}
	if out, err := s.enforceStopScopeForAttempt(ctx, store, run, runflowNode, true); err != nil {
		return out, err
	}
	// Task 10：节点执行由节点在 DAG 中的角色授权。放在 claim 与 workspace
	// 之前，越权的 Leader/引擎节点拿不到任何运行期副作用；拒绝理由是带
	// role/capability/actor 的 TeamPermissionDeniedError。
	if err := authorizeWorkflowNodeDispatch(node, runflowNode); err != nil {
		return RunflowNode{}, err
	}
	if node.Kind != NodeKindAgent {
		return RunflowNode{}, fmt.Errorf("node %q is %s, not agent", node.ID, node.Kind)
	}
	if runflowNode.ID == "" || runflowNode.RunID != run.ID || runflowNode.NodeID != node.ID {
		return RunflowNode{}, fmt.Errorf("node run %q does not belong to run/node %s/%s", runflowNode.ID, run.ID, node.ID)
	}
	// 落行的是**实际会跑的档**：节点 params 优先，其次继承 workflow 默认模型。
	// 运行视图与 Router 的 inspect_run 都读这张行，写裸 params 会让「继承默认」
	// 的节点显示成没设模型。
	//
	// Task 9：claim 之前把实际 Connector 与能力依据冻结到行上。已有 CapabilityBasis
	// 的行（重试/答复/恢复）直接沿用行上的选择，不按当前节点配置重新选 —— 否则
	// 「已启动节点不可改」会把跑了一半的节点换到另一个 Connector 上。
	if strings.TrimSpace(runflowNode.CapabilityBasis) == "" {
		profile := run.Graph.AgentProfileFor(node)
		resolved, basis, err := ResolveWorkflowNodeConnector(profile, node)
		if err != nil {
			// Capability failures are durable node failures, not queued attempts.
			return s.failWorkflowNodeBeforeStart(ctx, store, run, node, runflowNode, err)
		}
		runflowNode.Agent = resolved.Agent
		runflowNode.Model = resolved.Model
		runflowNode.CapabilityBasis = basis
	}
	// 项目并发闸在执行收口点占格：pending 受管任务认领前原子抬到 running（取代原
	// markTaskRuntimeRunning 抬升）；满额已排队（幂等保序）并返回 ErrProjectExecLimitReached。
	if err := s.admitExecSlotForAttempt(ctx, store, run.TaskID); err != nil {
		return RunflowNode{}, err
	}
	runflowNode.Status = RunflowNodePending
	if runflowNode.Input == nil {
		runflowNode.Input = map[string]any{"prompt": node.Params["prompt"]}
	}
	claimed, won, err := store.claimRunflowNode(ctx, runflowNode, run.GraphHash)
	if err != nil {
		return RunflowNode{}, err
	}
	if !won {
		// A persisted queued row is not "already executed": it is the restart or
		// retry path. Only queued rows may be begun; running/terminal rows are
		// somebody else's living attempt (or history) and are never re-dispatched.
		if !workflowNodeUnsent(claimed) {
			return claimed, nil
		}
	}
	runflowNode = claimed
	started := time.Now().UTC()
	if err := store.beginRunflowNode(ctx, runflowNode, started, run.GraphHash); err != nil {
		if errors.Is(err, ErrRunflowNodeNotPending) {
			// Lost the queued→running race to a cancel/finish. Report the row's
			// current truth without starting an external turn.
			if current, rerr := store.RunflowNodeByID(ctx, runflowNode.ID); rerr == nil {
				return current, nil
			}
			return runflowNode, nil
		}
		return runflowNode, err
	}
	runflowNode.Status = RunflowNodeRunning
	runflowNode.StartedAt = started
	if out, err := s.enforceStopScopeForAttempt(ctx, store, run, runflowNode, true); err != nil {
		return out, err
	}
	// Dispatch-aligned explicit-model gate: fail here — before any workspace is
	// prepared — instead of silently running on a harness default. Validate the
	// effective profile (graph params plus frozen connector), not just the row.
	effectiveProfile := frozenExecutionProfile(run.Graph.AgentProfileFor(node), runflowNode)
	if err := validateWorkflowNodeModel(effectiveProfile, runflowNode.CapabilityBasis, runflowNode.NodeID); err != nil {
		return s.failWorkflowNodeAttempt(ctx, store, run, node, runflowNode, err, map[string]any{"error": err.Error()})
	}
	// 先确定物理 workspace 再起外部回合：没有可得目录/写权限时绝不调用 Agent。
	// 独立树在这一步创建并由 RunflowNode 持久认领；Task 2 阶段所有终态都保留树，
	// merge/close 由 Task 3 接管。
	lease, err := s.PrepareWorkflowNodeWorktree(ctx, store, run, node, runflowNode)
	if err != nil {
		status, eventType := RunflowNodeFail, WorkflowEventNodeFailed
		if errors.Is(err, ErrWorktreeOwnerConflict) || errors.Is(err, ErrWorktreeNeedsUser) {
			// owner/branch 冲突需要人处理，不是执行失败：停在等待上。
			status, eventType = RunflowNodePending, WorkflowEventNodeBlocked
			runflowNode.PendingReason = RunflowNodePendingReasonAwaitingUser
		}
		finished, ferr := s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, status, eventType,
			map[string]any{"error": err.Error()}, err.Error())
		if ferr != nil {
			return finished, ferr
		}
		return finished, err
	}
	// The lease is the physical writer gate for this node's workspace. It must
	// be released before ANY terminal path: finalize projects the result and may
	// deliver a queued comment into that same workspace, which re-acquires the
	// same non-reentrant gate. Holding the lease through finalize deadlocks the
	// driver and leaks the gate. Release is idempotent, so the defer stays as a
	// panic/early-return backstop.
	defer lease.Release()
	runflowNode = lease.RunflowNode
	if out, err := s.enforceStopScopeForAttempt(ctx, store, run, runflowNode, true); err != nil {
		return out, err
	}
	exec, err := s.prepareWorkflowNodeAt(ctx, store, run, node, runflowNode, lease.RootPath)
	if err != nil {
		lease.Release()
		return s.failWorkflowNodeAttempt(ctx, store, run, node, runflowNode, err, map[string]any{"error": err.Error()})
	}
	if key := strings.TrimSpace(exec.RunflowNode.SessionKey); key != "" {
		if err := store.BindWorkflowNodeSession(ctx, runflowNode, key); err != nil {
			lease.Release()
			return s.failWorkflowNodeAttempt(ctx, store, run, node, runflowNode, err, map[string]any{"error": err.Error()})
		}
		runflowNode.SessionKey = key
		// 空闲阶段的留言跟到这次尝试；上一轮失败/取消留下的 needs_user 留言
		// 也重新挂上。节点这次成功结束就会按正常 FIFO 投递。
		if err := s.attachCommentsToStartedAttempt(ctx, store, run.TaskID, runflowNode, key); err != nil {
			lease.Release()
			return s.failWorkflowNodeAttempt(ctx, store, run, node, runflowNode, err, map[string]any{"error": err.Error()})
		}
	}
	if out, err := s.enforceStopScopeForAttempt(ctx, store, run, runflowNode, true); err != nil {
		lease.Release()
		return out, err
	}
	result, err := s.RunPreparedWorkflowNode(ctx, exec)
	// The external turn is over: the workspace is no longer being written by
	// this node. Everything below is persistence/projection/merge, and comment
	// delivery must be able to take the gate itself.
	lease.Release()
	if out, serr := s.enforceStopScopeForAttempt(ctx, store, run, runflowNode, true); serr != nil {
		return out, serr
	}
	if err != nil {
		// Transport/send failure: no proof the agent did or did not act. Fail the
		// attempt (explicit, visible) and leave retry to a new attempt.
		return s.failWorkflowNodeAttempt(ctx, store, run, node, runflowNode, err, map[string]any{"error": err.Error()})
	}
	return s.finishOriginalWorkflowResult(ctx, store, run, node, runflowNode, result)
}

// failWorkflowNodeAttempt persists the failure and still returns the cause: the
// caller (driver/HTTP) must see the failed attempt, not a silent nil.
func (s *Service) failWorkflowNodeAttempt(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode, cause error, output map[string]any) (RunflowNode, error) {
	finished, err := s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, RunflowNodeFail,
		WorkflowEventNodeFailed, output, cause.Error())
	if err != nil {
		return finished, err
	}
	return finished, cause
}

// workflowWorktreeOutput 把合并事实投影到 RunflowNode output。没有独立树（零值）
// 时不写任何键，保持共享主树节点的输出形状不变。
func workflowWorktreeOutput(res WorkflowNodeWorktreeResult) map[string]any {
	if !res.Merged && res.Commit == "" && len(res.ConflictFiles) == 0 && res.CloseError == "" {
		return nil
	}
	out := map[string]any{"merged": res.Merged}
	if res.Commit != "" {
		out["commit"] = res.Commit
	}
	if len(res.ConflictFiles) > 0 {
		out["conflict_files"] = res.ConflictFiles
	}
	if res.CloseError != "" {
		out["close_error"] = res.CloseError
	}
	return out
}

// workflowDriverStopped 报告错误是否只是执行上下文被取消（操作员停止、
// 暂停/停机）。它不是节点执行结果，不能在已死上下文上写终态失败。
func workflowDriverStopped(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// workflowNeedsUserMergeError 区分「需要人处理」和「执行失败」：冲突与脏主树
// 都要求保留两边现场并等用户，不能笼统标成 fail。
func workflowNeedsUserMergeError(err error) bool {
	// 冲突解完只差一次 commit 也是人要做的事；当执行失败会丢掉可提交成果。
	return workflowErrAs[*MergeConflictError](err) || workflowErrAs[*FinishWorktreeDirty](err) ||
		workflowErrAs[*FinishWorktreeUserChanges](err) || errors.Is(err, ErrWorktreeNeedsUser)
}

func workflowErrAs[T error](err error) bool {
	var target T
	return errors.As(err, &target)
}

// finalizeWorkflowNodeWithWorktree 收尾一个已报告 done 的独立树节点。
//
// 锁的顺序就是正确性，但两把锁不能嵌套等待：
//  1. 收尾锁内重读 running 并写 agent-done 证据，然后**释放**收尾锁；
//  2. 在锁外等待主 checkout 的 writer gate（另一个写者可能在跑 agent 回合，
//     这里可能等很久，绝不能握着收尾锁等，否则操作员取消被无关写者阻塞）；
//  3. 拿到 gate 后重新取收尾锁、重读状态：取消/另一个收尾在这期间赢了就
//     直接返回，连 merge 都不发生；
//  4. 锁内完成 merge + 终态 CAS，然后释放两把锁再做投影/留言投递。
func (s *Service) finalizeWorkflowNodeWithWorktree(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode, output map[string]any, reason string) (RunflowNode, error) {
	unlock := s.lockWorkflowNodeFinish(runflowNode.ID)
	fresh, err := store.RunflowNodeByID(ctx, runflowNode.ID)
	if err != nil {
		unlock()
		return runflowNode, err
	}
	if fenced, ferr := s.enforceStopScopeForAttemptLocked(ctx, store, run, fresh); ferr != nil {
		unlock()
		return fenced, ferr
	}
	if fresh.Status != RunflowNodeRunning || fresh.ExecutionGen != runflowNode.ExecutionGen || fresh.BindingVersion != runflowNode.BindingVersion || fresh.SessionKey != runflowNode.SessionKey {
		// 操作员取消/另一个收尾已经赢了：绝不在这里补 merge。
		unlock()
		return fresh, nil
	}
	runflowNode = fresh
	// 独立树节点在 merge 之前先把「agent 已返回」写成持久证据：进程可能
	// 正好死在 merge 前后，重启时靠它幂等续 merge 而不是把 agent 重跑一遍。
	// 重入的收尾不得重复写同一条证据（恢复正常路径也不依赖重复事件）。
	_, recorded, rerr := s.workflowNodeAgentDoneOutput(ctx, store, runflowNode)
	if rerr != nil {
		unlock()
		return runflowNode, rerr
	}
	if !recorded {
		if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{
			RunID: run.ID, Type: WorkflowEventNodeAgentDone, NodeID: node.ID,
			RunflowNodeID: runflowNode.ID,
			Payload:       map[string]any{"output": output, "reason": reason, "execution_gen": runflowNode.ExecutionGen, "binding_version": runflowNode.BindingVersion, "session_key": runflowNode.SessionKey},
		}); err != nil {
			// 没写进证据就别继续 merge：宁可留 running 等恢复判 unknown，
			// 也不要制造一个重启后无法解释的合并。
			unlock()
			return runflowNode, err
		}
	}
	unlock()
	// 解析与等待 gate 都在收尾锁之外。独立的 RunflowNode 工作树只有在节点真的
	// done 后才合并；失败/阻塞/unknown 保留现场（D7–D9）。合并目标是 Run
	// 创建时的快照，绝不由这里补默认值。
	plan, hasMerge, prepErr := s.prepareWorkflowNodeMerge(ctx, store, run, runflowNode)
	releaseGate := func() {}
	if prepErr == nil {
		releaseGate, prepErr = s.acquireWorkflowMergeGate(ctx, plan, hasMerge)
	}
	if prepErr != nil {
		releaseGate()
		if workflowDriverStopped(prepErr) {
			// 等待 gate 期间操作员停止了 driver（或进程在停机）。不能按执行
			// 失败落终态：取消可能已经赢了 CAS，而取消没赢时 agent-done 证据
			// 还在，重启恢复会续 merge，不会重跑 Agent。
			current, rerr := store.RunflowNodeByID(context.WithoutCancel(ctx), runflowNode.ID)
			if rerr == nil {
				return current, ctx.Err()
			}
			return runflowNode, fmt.Errorf("%w; reload node run: %v", prepErr, rerr)
		}
		output["worktree_error"] = prepErr.Error()
		if workflowNeedsUserMergeError(prepErr) {
			runflowNode.PendingReason = RunflowNodePendingReasonAwaitingUser
			return s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, RunflowNodePending,
				WorkflowEventNodeBlocked, parkRunflowOutput(output, "awaiting_merge"), prepErr.Error())
		}
		if workflowDriverStopped(ctx.Err()) {
			current, readErr := store.RunflowNodeByID(context.WithoutCancel(ctx), runflowNode.ID)
			if readErr != nil {
				return runflowNode, fmt.Errorf("reload node run after cancelled preparation: %w (prep: %v)", readErr, prepErr)
			}
			return current, ctx.Err()
		}
		if workflowDriverStopped(prepErr) {
			current, readErr := store.RunflowNodeByID(context.WithoutCancel(ctx), runflowNode.ID)
			if readErr != nil {
				return runflowNode, fmt.Errorf("reload node run after stopped preparation: %w (prep: %v)", readErr, prepErr)
			}
			return current, prepErr
		}
		return s.failWorkflowNodeAttempt(ctx, store, run, node, runflowNode, prepErr, output)
	}
	unlock = s.lockWorkflowNodeFinish(runflowNode.ID)
	// Gate acquisition and driver cancellation can become ready together. A
	// cancelled context must not turn the post-gate read into a stale running
	// response; the operator's terminal row is already persisted by this point.
	fresh, err = store.RunflowNodeByID(context.WithoutCancel(ctx), runflowNode.ID)
	if err != nil {
		unlock()
		releaseGate()
		return runflowNode, fmt.Errorf("reload node run after gate acquisition: %w", err)
	}
	if fenced, ferr := s.enforceStopScopeForAttemptLocked(ctx, store, run, fresh); ferr != nil {
		unlock()
		releaseGate()
		return fenced, ferr
	}
	if fresh.Status != RunflowNodeRunning || ctx.Err() != nil {
		// Gate 等待期间取消赢了：释放 gate，绝不补 merge。
		unlock()
		releaseGate()
		return fresh, ctx.Err()
	}
	runflowNode = fresh
	var merged WorkflowNodeWorktreeResult
	var mergeErr error
	if hasMerge {
		merged, mergeErr = s.executeWorkflowNodeMerge(ctx, plan)
	}
	if worktree := workflowWorktreeOutput(merged); worktree != nil {
		output["worktree"] = worktree
	}
	if mergeErr != nil {
		unlock()
		releaseGate()
		if workflowDriverStopped(mergeErr) {
			// Merge may observe cancellation after the operator has already won the
			// RunflowNode terminal transition. Return the persisted row; never report a
			// stale running snapshot or reinterpret cancellation as merge failure.
			current, readErr := store.RunflowNodeByID(context.WithoutCancel(ctx), runflowNode.ID)
			if readErr != nil {
				return runflowNode, fmt.Errorf("reload node run after cancelled merge: %w (merge: %v)", readErr, mergeErr)
			}
			return current, mergeErr
		}
		reason := mergeErr.Error()
		output["worktree_error"] = reason
		if workflowNeedsUserMergeError(mergeErr) {
			// 冲突 / 脏主 checkout 都不是「节点执行失败」：两边现场都保留，
			// 停在等待上，需要人处理后再收敛。
			runflowNode.PendingReason = RunflowNodePendingReasonAwaitingUser
			return s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, RunflowNodePending,
				WorkflowEventNodeBlocked, parkRunflowOutput(output, "awaiting_merge"), reason)
		}
		return s.failWorkflowNodeAttempt(ctx, store, run, node, runflowNode, mergeErr, output)
	}
	if fenced, ferr := s.enforceStopScopeForAttemptLocked(ctx, store, run, runflowNode); ferr != nil {
		unlock()
		releaseGate()
		return fenced, ferr
	}
	finished, err := s.persistWorkflowNodeTerminal(ctx, store, runflowNode, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, output, reason)
	unlock()
	releaseGate()
	if err != nil {
		return finished, err
	}
	return s.finalizeWorkflowNodeTerminal(ctx, store, run, node, finished, RunflowNodeSuccess,
		WorkflowEventNodeSucceeded, output, reason)
}

func (s *Service) finalizeWorkflowNodeResult(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode, result WorkflowNodeResult) (RunflowNode, error) {
	if err := authorizeWorkflowNodeResultReport(node, runflowNode); err != nil {
		return runflowNode, err
	}
	output := result.Output
	if output == nil {
		output = map[string]any{}
	}
	output["outcome"] = string(result.Outcome)
	if reason := strings.TrimSpace(result.Reason); reason != "" {
		output["reason"] = reason
	}
	switch result.Outcome {
	case WorkflowNodeDone:
		if strings.TrimSpace(runflowNode.WorktreeID) != "" {
			return s.finalizeWorkflowNodeWithWorktree(ctx, store, run, node, runflowNode, output, result.Reason)
		}
		return s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, RunflowNodeSuccess,
			WorkflowEventNodeSucceeded, output, result.Reason)
	case WorkflowNodeBlocked:
		if question, _ := output["question"].(string); strings.TrimSpace(question) != "" {
			// 带问题的 blocked：停在「等待回答」上，答案由 Router/用户给出。
			runflowNode.PendingReason = RunflowNodePendingReasonAwaitingAnswer
		}
		return s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, RunflowNodePending,
			WorkflowEventNodeBlocked, output, result.Reason)
	case WorkflowNodeSilent:
		return s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, RunflowNodePending,
			WorkflowEventNodeSilent, output, result.Reason)
	default:
		// 结果无法证明：停在 pending + recovery_required，由恢复对账按会话
		// 证据定论；绝不按「成功」或「失败」草率结算，也不自动重跑。
		runflowNode.PendingReason = RunflowNodePendingReasonRecoveryRequired
		// park 标记必须带上：没有它引擎会把「待核实」当「可启动」重新拉起。
		output = parkRunflowOutput(output, RunflowNodePendingReasonRecoveryRequired)
		return s.finishWorkflowNodeAttempt(ctx, store, run, node, runflowNode, RunflowNodePending,
			WorkflowEventNodeUnknown, output, result.Reason)
	}
}

func (s *Service) finishWorkflowNodeAttempt(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode, status, eventType string, output map[string]any, reason string) (RunflowNode, error) {
	if err := authorizeWorkflowNodeResultReport(node, runflowNode); err != nil {
		return runflowNode, err
	}
	if out, err := s.enforceStopScopeForAttempt(ctx, store, run, runflowNode, true); err != nil {
		return settledStopScopeResult(ctx, store, run, out, err)
	}
	finished, err := s.persistWorkflowNodeTerminal(ctx, store, runflowNode, status, eventType, output, reason)
	if err != nil {
		return finished, err
	}
	return s.finalizeWorkflowNodeTerminal(ctx, store, run, node, finished, status, eventType, output, reason)
}

// persistWorkflowNodeTerminal 只做「running → 终态」的 CAS + 账本事件。
// 与后续投影/活动/留言投递拆开，是为了让合并收尾能在锁内完成 CAS、锁外做
// 可能很慢的续聊投递（取消不必等一条 agent 回合）。
func (s *Service) persistWorkflowNodeTerminal(ctx context.Context, store *TaskStore, runflowNode RunflowNode, status, eventType string, output map[string]any, reason string) (RunflowNode, error) {
	finished := time.Now().UTC()
	payload := map[string]any{"status": status}
	if reason != "" {
		payload["reason"] = reason
	}
	if err := store.FinishRunflowNode(ctx, runflowNode, status, output, finished, eventType, payload); err != nil {
		return runflowNode, err
	}
	runflowNode.Status = status
	runflowNode.Output = output
	runflowNode.FinishedAt = finished
	return runflowNode, nil
}

func (s *Service) finalizeWorkflowNodeTerminal(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode, status, eventType string, output map[string]any, reason string) (RunflowNode, error) {
	// 每一步都尽量执行：行已经是终态，若中途出错就返回，留言会永远留在
	// queued（该 RunflowNode 之后不会再有收尾回调）。先把能做的做完，再报第一个错误。
	var firstErr error
	record := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	// Inner loop nodes are projected per iteration by the loop driver, never
	// onto the run-level NodeStates/NodeOutputs. Persisting the outer projection
	// here would collide across iterations and shadow a same-id top-level node.
	if runflowNode.LoopPath == "" {
		applied, err := s.saveWorkflowNodeProjection(ctx, store, run, runflowNode, status, output)
		if err == nil && !applied {
			return store.RunflowNodeByID(ctx, runflowNode.ID)
		}
		record(err)
	}
	record(s.ensureWorkflowBlockedQuestionAsk(ctx, store, run, node, runflowNode, output))

	// 对话流归 Router（ActivityService）所有：节点终态只在它自己那一轮回复上
	// 写进度，绝不新开一条活动行。一轮运行只对应一条 Agent 回复。
	s.updateWorkflowReplyProgress(ctx, store, run, node.ID)
	// D3：节点报告完成后，先把绑定到它的排队留言按 FIFO 续聊到同一 session，
	// 再让 driver 评估出边。失败/阻塞的节点不转发留言，直接进入 blocked。
	//
	// 顺序很关键：必须排在任务终态投影**之前**。单节点图完成时，投影会把任务
	// 直接写成 success；先投影再投递，reconcile 就会看到终态任务并把这条属于
	// 已完成节点的留言 block 掉，违反「同一 RunflowNode 结束后 FIFO 发回同一 session」。
	record(s.reconcileWorkflowCommentsAfterRunflowNode(ctx, store, run, runflowNode, status))
	if runflowNode.LoopPath == "" && !workflowBatchProjectionDeferred(ctx) {
		// projectWorkflowTaskStatus refuses to overwrite pause/cancel; the
		// finishing callback must obey the same rule as the driver.
		record(s.projectWorkflowTaskStatus(ctx, store, run))
	}
	record(s.confirmTerminalStopScopeAfterProjection(ctx, store, run.TaskID, reason))
	// 运行态变更必须同时到达看板（投影 + 广播），不能只落库。
	if detail, err := store.GetDetail(ctx, run.TaskID); err == nil && s.Runner != nil {
		s.Runner.TaskUpdated(detail.Task.RootID, detail)
	}
	// 终态那一刻自动收尾可能正被「Run 还有 open 节点」挡下（见
	// maybeAutoFinishWorktree / autoFinishRunStillOpen）。任务已终态/已归档时，
	// 每个顶层节点落定就补一次触发：本节点很可能就是最后一个 open 节点。
	// 重复触发由 finish_auto_queued 事件去重，不会多排。
	if runflowNode.LoopPath == "" {
		if task, err := store.GetTask(ctx, run.TaskID); err == nil &&
			(isTerminalStatus(task.Status) || strings.TrimSpace(task.ArchivedAt) != "") {
			s.maybeAutoFinishWorktree(ctx, task.RootID, task.ID)
		}
	}
	return runflowNode, firstErr
}
