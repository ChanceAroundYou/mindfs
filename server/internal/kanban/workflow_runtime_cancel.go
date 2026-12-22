package kanban

import (
	"context"
	"log"
	"strings"
	"time"
)

// 取消/中断的分步收尾（Plan 2026-11-18 集成拆分：原在 workflow_runtime.go，
// 文件超过 500 行硬线后按职责拆出；仅移动代码，语义不变）。

// cancelOpenRunflowNodes snapshots open rows, asks the adapter to stop
// their live turns, then marks them cancelled while they are still open. Doing
// the marking before the driver context is cancelled is deliberate: a finishing
// callback must lose the CAS and preserve the operator's terminal state.
// Run-level cancellation also closes waiting_user rows: parking on an
// approval/question must not survive a whole-run stop.
func (s *Service) cancelOpenRunflowNodes(ctx context.Context, rootID string, store *TaskStore, runID, reason string) error {
	return s.cancelRunflowNodes(ctx, rootID, store, runID, reason, true)
}

// cancelOpenAgentRunflowNodes is the operator Complete/Fail variant: it
// stops running agent turns but leaves an undecided human gate as
// historical waiting evidence. Completing a task must not rewrite the
// record of what was still awaiting a human decision.
func (s *Service) cancelOpenAgentRunflowNodes(ctx context.Context, rootID string, store *TaskStore, runID, reason string) error {
	return s.cancelRunflowNodes(ctx, rootID, store, runID, reason, false)
}

func (s *Service) cancelRunflowNodes(ctx context.Context, rootID string, store *TaskStore, runID, reason string, includeWaitingUser bool) error {
	var open []RunflowNode
	var err error
	if includeWaitingUser {
		open, err = store.ListCancellableRunflowNodes(ctx, runID)
	} else {
		open, err = store.ListOpenRunflowNodes(ctx, runID)
		if err != nil {
			return err
		}
		// Complete/Fail 不收停在等批准的门禁行：审批是人的决定，任务收口不能把
		//「还在等人批」改写成已取消。旧词表的 waiting_user 天然不在 open 集合，
		// 现在门禁停在 pending + awaiting_approval，必须在这里排除。
		kept := open[:0]
		for _, nr := range open {
			if nr.PendingReason == RunflowNodePendingReasonAwaitingApproval {
				continue
			}
			kept = append(kept, nr)
		}
		open = kept
	}
	s.interruptRunflowNodes(ctx, rootID, open)
	for _, nr := range open {
		// 与合并收尾共用锁：agent 已返回、正在 merge 的行不能被这里改成
		// cancelled；等收尾 CAS 成功后，这次取消自然 CAS 失败（changed=false）。
		unlock := s.lockWorkflowNodeFinish(nr.ID)
		changed, cerr := store.CancelRunflowNode(ctx, nr, reason)
		unlock()
		if cerr != nil {
			return cerr
		}
		if changed {
			if _, aerr := NewPendingAskStore(store.db).EndOpenWorkflowQuestionAsksForRunflowNode(ctx, nr.ID, reason); aerr != nil {
				return aerr
			}
		}
	}
	// 打断回合不等于收掉进程：CancelSessionTurn 只停当前回合，CLI 进程继续活着。
	// 只打断不收进程就是 #22 的根因——节点被取消后进程不退出，下一轮 driver 看到
	// 还有活会话就再拉一个新 attempt，同一节点叠出多个还在跑的 CLI，而被取消那一轮
	// 的输出还会被 router_events 当成节点进展收走。收尾已落库，这里收进程失败也不
	// 回改状态，只记日志。
	s.terminateRunflowNodes(ctx, rootID, store, runID, open)
	return nil
}

// terminateRunflowNodes 关掉这一轮 Run 里**专开**的节点会话，让 agent 池杀掉
// 整棵进程树。两类会话刻意不收：
//
//   - 任务主会话：取消一轮 Run 不该销毁用户的对话主线。
//   - Run 已绑定的会话：它是这一轮 Run 的会话本体，收掉会连带拆掉整轮的绑定。
//
// 默认的 new_session 让每个 attempt 专开一条会话，正是会堆积的那些，所以只收它们。
func (s *Service) terminateRunflowNodes(ctx context.Context, rootID string, store *TaskStore, runID string, open []RunflowNode) {
	terminator := s.workflowTerminatorFor(rootID)
	if terminator == nil {
		return
	}
	timeout := s.workflowCancelTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	run, err := store.RunflowByID(ctx, runID)
	if err != nil {
		log.Printf("[kanban] terminate.skip run=%s err=%v", runID, err)
		return
	}
	mainKey, err := store.TaskMainSessionKey(ctx, run.TaskID)
	if err != nil {
		log.Printf("[kanban] terminate.skip run=%s task=%s err=%v", runID, run.TaskID, err)
		return
	}
	runKey := strings.TrimSpace(run.SessionKey)

	for _, nr := range open {
		key := strings.TrimSpace(nr.SessionKey)
		if key == "" || key == mainKey || key == runKey {
			continue
		}
		// 兄弟保护（I-1）：同一会话绑着其它非终态 RunflowNode 时不收会话——
		// CloseSession 杀整棵进程树，那个进程同时在服务兄弟节点。行状态仍由
		// 调用方置终态，进程留到自然结束。批量取消路径在 terminate 前已把行
		// 置 cancelled，所以先看入参快照，快照没拦住的再查库（单行取消路径）。
		siblings := 0
		for _, other := range open {
			if other.ID != nr.ID && strings.TrimSpace(other.SessionKey) == key {
				siblings++
			}
		}
		if siblings == 0 {
			shared, err := store.CountOpenRunflowNodesOnSession(ctx, run.ID, key, nr.ID)
			if err != nil {
				log.Printf("[kanban] terminate.shared_check_failed node_run=%s session=%s err=%v; skip terminate", nr.ID, key, err)
				continue
			}
			siblings = shared
		}
		if siblings > 0 {
			log.Printf("[kanban] terminate.skip_shared node_run=%s session=%s siblings=%d", nr.ID, key, siblings)
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, timeout)
		if terr := terminator.TerminateWorkflowNode(tctx, nr); terr != nil {
			log.Printf("[kanban] terminate.failed node_run=%s session=%s err=%v", nr.ID, key, terr)
		} else {
			log.Printf("[kanban] terminate.done node_run=%s session=%s", nr.ID, key)
		}
		cancel()
	}
}

// interruptRunflowNodes asks the adapter to stop the live turn behind each
// running row. It is bounded per row: an SDK that never acknowledges must not
// hold an operator verb hostage. Terminal state is persisted by the caller
// afterwards, so a late adapter reply cannot rewrite it.
func (s *Service) interruptRunflowNodes(ctx context.Context, rootID string, open []RunflowNode) {
	canceller := s.workflowCancellerFor(rootID)
	timeout := s.workflowCancelTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	for _, nr := range open {
		if nr.Status != RunflowNodeRunning || strings.TrimSpace(nr.SessionKey) == "" || canceller == nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		_ = canceller.CancelWorkflowNode(cctx, nr)
		cancel()
	}
}

// stopWorkflowDriver cancels the single-flight driver so it cannot claim the
// next node. The driver itself only exits after its current step returns; the
// caller has already made the observable rows terminal, so that step's late
// write is a CAS no-op.
func (s *Service) stopWorkflowDriver(rootID, taskID string) {
	s.mu.Lock()
	if d := s.workflowDrives[workflowDriveKey(rootID, taskID)]; d != nil {
		d.pending = false
		d.cancel()
	}
	s.mu.Unlock()
}
