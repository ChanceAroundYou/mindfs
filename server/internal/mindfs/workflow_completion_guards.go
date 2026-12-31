package mindfs

import (
	"context"
	"fmt"
	"strings"
)

// applyCompletionGuards 追加 12.4 的统一完成守卫。只在失败时追加条目，
// 保持通过报告既有的条目形状，不破坏调用方对契约项的消费。
func (s *Service) applyCompletionGuards(ctx context.Context, store *TaskStore, task Task, run *Runflow, rows []RunflowNode, rowsErr error, report *CompletionReport) {
	if report == nil || !completionItemsPassed(report.Items) {
		return
	}
	var guardItems []CompletionItemStatus
	if item := evaluateNecessaryNodesGuard(run, rows, rowsErr); item != nil {
		guardItems = append(guardItems, *item)
	}
	if item := s.evaluateWorktreeFinishGuard(ctx, store, task); item != nil {
		guardItems = append(guardItems, *item)
	}
	if item := evaluateOpenAskGuard(ctx, store, task); item != nil {
		guardItems = append(guardItems, *item)
	}
	if item := evaluatePendingQueueGuard(ctx, store, task); item != nil {
		guardItems = append(guardItems, *item)
	}
	if len(guardItems) == 0 {
		return
	}
	report.Items = append(report.Items, guardItems...)
	for _, item := range guardItems {
		if !item.Pass {
			report.Passed = false
		}
	}
}

func evaluateNecessaryNodesGuard(run *Runflow, rows []RunflowNode, rowsErr error) *CompletionItemStatus {
	if run == nil || len(run.Graph.Nodes) == 0 {
		return nil
	}
	if rowsErr != nil {
		return &CompletionItemStatus{
			ID: "necessary_nodes_ready", Label: "必要节点都已结束", Kind: "_necessary_nodes",
			Detail: "读取节点执行记录失败：" + rowsErr.Error(),
		}
	}
	var open, unresolved []string
	for _, node := range run.Graph.Nodes {
		id := strings.TrimSpace(node.ID)
		if id == "" {
			continue
		}
		if !completionNodeHasConclusion(run, rows, id) {
			open = append(open, id)
			continue
		}
		if !completionNodeSettled(run, rows, id) {
			unresolved = append(unresolved, id)
		}
	}
	if len(open) == 0 && len(unresolved) == 0 {
		return nil
	}
	var parts []string
	if len(open) > 0 {
		parts = append(parts, "还没有结论或仍在运行："+strings.Join(open, "、"))
	}
	if len(unresolved) > 0 {
		parts = append(parts, "未解决的必要失败："+strings.Join(unresolved, "、"))
	}
	return &CompletionItemStatus{
		ID: "necessary_nodes_ready", Label: "必要节点都已结束", Kind: "_necessary_nodes",
		Detail: strings.Join(parts, "；"),
	}
}

func (s *Service) evaluateWorktreeFinishGuard(ctx context.Context, store *TaskStore, task Task) *CompletionItemStatus {
	if !task.CreateWorktree {
		return nil
	}
	facts, err := s.inspectWorktreeFinishFacts(ctx, store, task)
	if err != nil {
		return &CompletionItemStatus{
			ID: "worktree_finish", Label: "工作区收尾已核对", Kind: "_worktree_finish",
			Detail: "核对 worktree 收尾事实失败：" + err.Error(),
		}
	}
	if facts.Finished {
		return nil
	}
	detail := strings.TrimSpace(facts.Reason)
	if detail == "" {
		detail = "工作区还没有完成收尾"
	}
	return &CompletionItemStatus{
		ID: "worktree_finish", Label: "工作区收尾已核对", Kind: "_worktree_finish",
		Detail: detail,
	}
}

func evaluateOpenAskGuard(ctx context.Context, store *TaskStore, task Task) *CompletionItemStatus {
	if store == nil || store.db == nil || strings.TrimSpace(task.ID) == "" {
		return nil
	}
	asks, err := NewPendingAskStore(store.db).ListOpenPendingAsks(ctx, PendingAskFilter{
		RootID: task.RootID, TaskID: task.ID,
	})
	if err != nil {
		return &CompletionItemStatus{
			ID: "no_blocking_asks", Label: "没有阻塞完成的 Ask/审批", Kind: "_pending_ask",
			Detail: "读取待处理 Ask/审批失败：" + err.Error(),
		}
	}
	// workflow 发布固化审批与 human gate 审批不阻塞任务完成：它们绑定的是
	// runflow/目录快照，不是任务本身的未答问题。迁移前这两类是 Activity 卡
	// （publish 卡 waiting_user / gate 卡 waiting_user），从不进这道门；
	// 迁到 pending_asks 后必须保持同一语义，否则「同回合 request_save +
	// complete_task」的既有流程会被新守卫拦死。
	blocking := asks[:0:0]
	for _, ask := range asks {
		// A recovery preflight may ignore only the same still-approved, unclaimed
		// completion card; execution must subsequently acquire the normal claim.
		if id, ok := ctx.Value(projectCompletionPreflightKey{}).(string); ok && id != "" &&
			ask.ID == id && ask.ActionKind == "project.complete_task" &&
			ask.Status == PendingAskStatusApproved && ask.ExecutionClaimToken == "" &&
			ask.ExecutionClaimedBy == "" && ask.ExecutionClaimedAt == nil {
			continue
		}
		// Only this actively claimed completion can ignore its own approval card.
		// Any other pending decision (including a second completion) still blocks.
		if own, ok := ctx.Value(projectCompletionClaimKey{}).(projectCompletionClaim); ok &&
			ask.ActionKind == "project.complete_task" && ask.Status == PendingAskStatusExecuting &&
			ask.ID == own.id && own.token != "" && ask.ExecutionClaimToken == own.token {
			continue
		}
		if ask.ActionKind == PendingAskActionWorkflowPublish || ask.Source == PendingAskSourceWorkflowGate {
			continue
		}
		blocking = append(blocking, ask)
	}
	if len(blocking) == 0 {
		return nil
	}
	ids := make([]string, 0, len(blocking))
	for _, ask := range blocking {
		label := strings.TrimSpace(ask.NodeID)
		if label == "" {
			label = strings.TrimSpace(ask.ID)
		}
		ids = append(ids, fmt.Sprintf("%s(%s/%s)", label, ask.Source, ask.Kind))
	}
	return &CompletionItemStatus{
		ID: "no_blocking_asks", Label: "没有阻塞完成的 Ask/审批", Kind: "_pending_ask",
		Detail: "仍有待处理的 Ask/审批：" + strings.Join(ids, "、"),
	}
}

func evaluatePendingQueueGuard(ctx context.Context, store *TaskStore, task Task) *CompletionItemStatus {
	if store == nil || strings.TrimSpace(task.ID) == "" {
		return nil
	}
	queue := store.MessageQueue()
	if queue == nil {
		return nil
	}
	pending, err := queue.ListPending(ctx, task.ID)
	if err != nil {
		return &CompletionItemStatus{
			ID: "no_pending_messages", Label: "没有仍需执行的队列消息", Kind: "_pending_queue",
			Detail: "读取待投递队列失败：" + err.Error(),
		}
	}
	if len(pending) == 0 {
		return nil
	}
	targets := make([]string, 0, len(pending))
	for _, msg := range pending {
		target := strings.TrimSpace(msg.TargetKind)
		if strings.TrimSpace(msg.NodeID) != "" {
			target += ":" + strings.TrimSpace(msg.NodeID)
		}
		if target == "" {
			target = msg.ID
		}
		targets = append(targets, target)
	}
	return &CompletionItemStatus{
		ID: "no_pending_messages", Label: "没有仍需执行的队列消息", Kind: "_pending_queue",
		Detail: fmt.Sprintf("还有 %d 条待投递消息：%s", len(pending), strings.Join(targets, "、")),
	}
}
