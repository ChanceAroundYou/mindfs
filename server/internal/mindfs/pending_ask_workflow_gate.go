package mindfs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
)

// PendingAskActionWorkflowGate 是「人工闸门确认」审批的 ActionKind。闸门节点
// 本身仍是权威状态（RunflowNode 停在 awaiting_user），这条待办是用户的回答
// 入口：前端只靠统一 pending-ask 端点可见、可回答。
const PendingAskActionWorkflowGate = "workflow.human_gate"

// workflowGatePendingAskID 从 gate 的 node-run 行派生确定 ID：同一 gate 重复
// 物化不会插出第二条（CreatePendingAsk 的 decision_id 去重兜底）。
func workflowGatePendingAskID(nodeRunID string) string { return "pending-ask:wf-gate:" + nodeRunID }

// ensureWorkflowGatePendingAsk 把 gate 的「等待你确认」落成统一审批待办。
// 每次 driver 路过都幂等补落（decision_id 去重）：首次物化落库失败时，后续
// 唤醒能补上；已决议的 gate 不补。失败只记日志，不阻塞工作流推进 —— feishu/CLI
// 入口仍可兜底决议。
//
// 活动流已退役：这条待办就是 gate「等你动手」的唯一真值，任务卡的
// pending_approval 与统一 pending-ask 端点都从它派生。节点名冻结进载荷，
// 卡片显示不必回查工作流图。
func (s *Service) ensureWorkflowGatePendingAsk(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, nr RunflowNode, prompt string) error {
	if s == nil || store == nil || run == nil {
		return errors.New("gate approval ask requires service, store and run")
	}
	userID := s.ApprovalUser()
	if userID == "" {
		return fmt.Errorf("%w: workflow gate approval requires user identity", ErrPendingAskInvalid)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	prompt = strings.TrimSpace(prompt)
	payload := map[string]any{
		"node_id":   nr.NodeID,
		"node_name": strings.TrimSpace(node.Name),
		"prompt":    prompt,
	}
	// 上游产出摘要回答「我在批什么」：只放可读文本。没有入边或入边没有产出时
	// 整个键省略，不让用户对着空块判断。它随待办冻结，卡片与统一端点都不必回查运行视图。
	if upstream := upstreamOutputSummaries(run, node.ID); len(upstream) > 0 {
		payload["upstream"] = upstream
	}
	_, err = NewPendingAskStore(store.db).CreatePendingAsk(ctx, PendingAskCreate{
		ID:         workflowGatePendingAskID(nr.ID),
		TaskID:     run.TaskID,
		RootID:     task.RootID,
		RunflowID:  run.ID,
		NodeID:     nr.NodeID,
		Source:     PendingAskSourceWorkflowGate,
		Kind:       PendingAskKindApproval,
		ActionKind: PendingAskActionWorkflowGate,
		ActionTarget: map[string]any{
			"node_id": nr.NodeID,
			"run_id":  run.ID,
		},
		ActionPayload: payload,
		ActionSummary: "等待你确认：" + prompt,
		ActionReason:  prompt,
		UserID:        userID,
		DecisionID:    "wf-gate:" + nr.ID,
	})
	return err
}

// settleWorkflowGatePendingAsk 在 gate 被决议后收口它的开放审批待办：无论哪个
// 入口决议（统一端点 / feishu / CLI / 自动通过），待办都按同一决定关闭，用户
// 只会看到一次生效的回答。决定以节点终态为准（success → approve，cancelled →
// reject）；收口后广播任务更新，让 pending_asks 投影当场消失。
func (s *Service) settleWorkflowGatePendingAsk(ctx context.Context, store *TaskStore, run *Runflow, nr RunflowNode, actor string) {
	if s == nil || store == nil || run == nil {
		return
	}
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(ctx, PendingAskFilter{
		Source:    PendingAskSourceWorkflowGate,
		Kind:      PendingAskKindApproval,
		RunflowID: run.ID,
		NodeID:    nr.NodeID,
		Status:    PendingAskStatusPending,
		Limit:     5,
	})
	if err != nil || len(asks) == 0 {
		return
	}
	decision := PendingAskDecisionReject
	if nr.Status == RunflowNodeSuccess {
		decision = PendingAskDecisionApprove
	}
	// 决议来源有 actor 时记到用户身上；系统路径（无 actor）记到控制面。
	// ActorUserID 留空：收口是代表决议结果的系统动作，真实决议人已在节点上。
	role := PendingAskActorController
	if strings.TrimSpace(actor) != "" {
		role = PendingAskActorUser
	}
	pending := NewPendingAskStore(store.db)
	settled := false
	for _, ask := range asks {
		if _, err := pending.DecideApproval(ctx, ask.ID, PendingAskDecisionInput{
			Decision:  decision,
			ActorRole: role,
		}); err != nil {
			if !errors.Is(err, ErrPendingAskNotOpen) {
				log.Printf("[mindfs/human-gate] gate approval ask settle failed id=%s err=%v", ask.ID, err)
			}
			continue
		}
		// approve 的落点是 approved（开放态）；gate 的「执行」就是刚发生的决议
		// 本身，所以立刻领取并完成，让待办收敛到 executed 终态，投影上不再
		// 挂着「已批准待执行」。reject 落 rejected 终态，无需领取。
		if decision == PendingAskDecisionApprove {
			claimToken := newID("gate-exec")
			if _, cerr := pending.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
				ActorRole:  PendingAskActorController,
				ClaimedBy:  "workflow_human_gate",
				ClaimToken: claimToken,
			}); cerr != nil {
				log.Printf("[mindfs/human-gate] gate approval ask claim failed id=%s err=%v", ask.ID, cerr)
			} else if _, cerr := pending.CompleteApprovalExecution(ctx, ask.ID, PendingAskExecutionCompletion{
				ClaimToken: claimToken,
				Succeeded:  true,
				Result:     map[string]any{"node_id": nr.NodeID, "run_id": run.ID, "node_status": string(nr.Status)},
			}); cerr != nil {
				log.Printf("[mindfs/human-gate] gate approval ask complete failed id=%s err=%v", ask.ID, cerr)
			}
		}
		settled = true
	}
	if settled {
		s.broadcastTask(ctx, store, run.TaskID)
	}
}

// AnswerWorkflowHumanGateApproval 执行一次对 gate 审批待办的用户决定：路由到
// ResolveWorkflowHumanGateAs（gate 节点的 CAS 是权威决议，保留过期/幂等语义），
// 待办由决议路径按同一决定收口。gate 已在别处决议时本待办作废并报告冲突 ——
// 用户的这次回答没有生效，不会留下「看起来批了」的假象。
func (s *Service) AnswerWorkflowHumanGateApproval(ctx context.Context, rootID, taskID, askID string, approve bool, note, userID string) (PendingAsk, error) {
	store, err := s.PendingAskStoreForRoot(rootID)
	if err != nil {
		return PendingAsk{}, err
	}
	ask, err := store.GetPendingAsk(ctx, askID)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.Kind != PendingAskKindApproval || ask.Source != PendingAskSourceWorkflowGate || ask.TaskID != taskID {
		return ask, fmt.Errorf("%w: %s is not a workflow gate approval of task %s", ErrPendingAskInvalid, askID, taskID)
	}
	if strings.TrimSpace(ask.NodeID) == "" {
		return ask, fmt.Errorf("%w: gate approval %s has no node binding", ErrPendingAskInvalid, askID)
	}
	decision := "reject"
	if approve {
		decision = "approve"
	}
	actor := ""
	if uid := strings.TrimSpace(userID); uid != "" {
		actor = "user:" + uid
	}
	_, rerr := s.ResolveWorkflowHumanGateAs(ctx, rootID, taskID, ask.NodeID, decision, "", strings.TrimSpace(note), actor)
	switch {
	case rerr == nil:
		// ResolveWorkflowHumanGateAs 已按同一决定收口本待办（含幂等重放）。
	case errors.Is(rerr, ErrWorkflowHumanGateAlreadyDecided):
		return s.invalidateGateApproval(ctx, store, ask, "gate was decided elsewhere; this answer did not take effect"), rerr
	case errors.Is(rerr, ErrRunflowNodeNotActionable), errors.Is(rerr, ErrWorkflowHumanGateNotWaiting):
		return s.invalidateGateApproval(ctx, store, ask, rerr.Error()), rerr
	default:
		// 其他失败（存储/唤醒等）：待办保持开放，可重试。
		return ask, rerr
	}
	final, ferr := store.GetPendingAsk(ctx, askID)
	if ferr != nil {
		final = ask
	}
	return final, nil
}

// invalidateGateApproval 把不再可操作的 gate 待办作废：终态、原因留痕，用户
// 列表里当场消失。作废失败不掩盖原始决议错误。
func (s *Service) invalidateGateApproval(ctx context.Context, store *PendingAskStore, ask PendingAsk, reason string) PendingAsk {
	invalidated, err := store.EndPendingAsk(ctx, ask.ID, PendingAskEnd{
		Outcome:   PendingAskEndInvalidated,
		Reason:    reason,
		ActorRole: PendingAskActorController,
	})
	if err != nil {
		log.Printf("[mindfs/human-gate] gate approval ask invalidate failed id=%s err=%v", ask.ID, err)
		return ask
	}
	return invalidated
}
