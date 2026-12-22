package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
)

// settleStuckRunflowSaveCards 结算重启后停在 running 的 Runflow「另存 Workflow」
// 审批卡（终审 M-1）。
//
// resolveRunflowSave 先原子 claim（waiting_user → running），再做 SaveWorkflow
// 与收尾；进程重启把决议 goroutine 带走后，卡片永远停在「处理中」。恢复在装配
// 期同步执行，此刻进程内不可能有决议者 —— 仍停在 running 的卡一定无人推进。
//
// 判据按 payload 里有无 SavedWorkflowID 分两路：
//   - 有：Workflow 已落盘，只是收尾没走完 —— 幂等回填展示文案收成 completed；
//   - 无：保存没走完 —— 收成 failed，提示用户重新发起。极端情形（SaveWorkflow
//     成功但 payload 回写失败）会被判成 failed：用户重发起会多建一份同名定义，
//     新旧并存、用户可见可选 —— 不静默丢数据。
func (s *Service) settleStuckRunflowSaveCards(ctx context.Context, store *TaskStore) {
	if s == nil || store == nil {
		return
	}
	acts := NewActivityStore(store.db)
	cards, err := acts.ListRunningWorkflowPublishCards(ctx)
	if err != nil {
		log.Printf("[kanban/recover] runflow save card scan failed err=%v", err)
		return
	}
	for _, act := range cards {
		s.settleOneStuckSaveCard(ctx, acts, act)
	}
}

func (s *Service) settleOneStuckSaveCard(ctx context.Context, acts *ActivityStore, act *TaskActivity) {
	var card workflowPublishCard
	if err := json.Unmarshal([]byte(act.PayloadJSON), &card); err != nil {
		log.Printf("[kanban/recover] runflow save card payload corrupt id=%s err=%v", act.ID, err)
		s.finishStuckSaveCard(ctx, acts, act, ActivityStatusFailed, "批准卡载荷损坏，无法确认保存结果；请重新发起另存请求。")
		return
	}
	if savedID := strings.TrimSpace(card.Request.SavedWorkflowID); savedID != "" {
		name, rev := "", ""
		if s.Workflows != nil {
			if wf, err := s.Workflows.GetWorkflow(ctx, savedID); err == nil {
				name, rev = wf.Name, wf.Revision
			}
		}
		s.finishStuckSaveCard(ctx, acts, act, ActivityStatusCompleted,
			fmt.Sprintf("已批准：Runflow `%s` 的运行图另存为新 Workflow「%s」（id=`%s`，rev=`%s`）。", card.Request.SourceRunID, name, savedID, rev))
		return
	}
	s.finishStuckSaveCard(ctx, acts, act, ActivityStatusFailed, "批准处理在保存落盘前中断，Workflow 未创建；请重新发起另存请求。")
}

// finishStuckSaveCard 条件结算：只有卡片仍在 running 才动，已收的卡不再碰。
func (s *Service) finishStuckSaveCard(ctx context.Context, acts *ActivityStore, act *TaskActivity, status, text string) {
	changed, err := acts.UpdateStatusFrom(ctx, act.ID, ActivityStatusRunning, status, &text)
	if err != nil {
		log.Printf("[kanban/recover] settle runflow save card failed id=%s err=%v", act.ID, err)
		return
	}
	if !changed {
		return
	}
	if err := acts.UpdateBody(ctx, act.ID, text); err != nil {
		log.Printf("[kanban/recover] runflow save card body update failed id=%s err=%v", act.ID, err)
	}
	updated, err := acts.Get(ctx, act.ID)
	if err != nil {
		log.Printf("[kanban/recover] runflow save card reload failed id=%s err=%v", act.ID, err)
		return
	}
	s.broadcastActivityUpdated(updated, map[string]any{"status": status, "body": text})
}
