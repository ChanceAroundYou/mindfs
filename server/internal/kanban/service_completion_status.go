package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// 完成证据清单的可读形态（Plan 2026-11-20 Task 8）：界面用它回答「还差什么」。
// 它是只读投影：报告取自落库的 CompletionReport，复核结论原样透出并标明来源，
// 不重新求值 —— 清单要和当时被驳回的那一轮一致，不能在读的时候换一份事实。
type CompletionItemView struct {
	Index     int    `json:"index"`
	ID        string `json:"id"`
	Label     string `json:"label"`
	Kind      string `json:"kind"`
	Pass      bool   `json:"pass"`
	NeedsUser bool   `json:"needs_user,omitempty"`
	// UserConfirmed / UserConfirmedNote 来自持久化的用户确认记录；即使报告
	// 还是被驳回时的快照，也要让界面看到「这一条已经由人确认」。
	UserConfirmed     bool   `json:"user_confirmed,omitempty"`
	UserConfirmedNote string `json:"user_confirmed_note,omitempty"`
	Detail            string `json:"detail"`
}

type TaskCompletionView struct {
	Present         bool                 `json:"present"`
	Status          string               `json:"status"`
	ContractSource  string               `json:"contract_source,omitempty"`
	Items           []CompletionItemView `json:"items"`
	Passed          bool                 `json:"passed"`
	NeedsUser       bool                 `json:"needs_user,omitempty"`
	RepairsUsed     int                  `json:"repairs_used"`
	RepairsMax      int                  `json:"repairs_max"`
	VerifierVerdict string               `json:"verifier_verdict"`
	UpdatedAt       string               `json:"updated_at"`
	// UserConfirmationError 记录确认记录读取失败（系统故障），与「没有确认」
	// 区分开，避免把故障投影成用户尚未确认。
	UserConfirmationError string `json:"user_confirmation_error,omitempty"`
	// Usage 是这一轮 Run 的用量差分（Task 13）。读不到时是 null —— 不是 0。
	Usage *CompletionUsage `json:"usage"`
}

// TaskCompletionStatus 读任务当前的完成记录。任务不存在返回错误；没有记录时
// found=false（HTTP 层回 completion: null，与「有记录但一条都不通过」区分开）。
func (s *Service) TaskCompletionStatus(ctx context.Context, rootID, taskID string) (TaskCompletionView, bool, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return TaskCompletionView{}, false, err
	}
	if _, err := store.GetTask(ctx, taskID); err != nil {
		return TaskCompletionView{}, false, err
	}
	row, found, err := store.GetTaskCompletion(ctx, taskID)
	if err != nil || !found {
		return TaskCompletionView{}, false, err
	}
	view := TaskCompletionView{
		Present:         true,
		Status:          row.Status,
		RepairsUsed:     row.RepairsUsed,
		RepairsMax:      defaultCompletionMaxRepairs,
		VerifierVerdict: row.VerifierVerdict,
		UpdatedAt:       row.UpdatedAt.UTC().Format(time.RFC3339),
	}
	var report CompletionReport
	if json.Unmarshal([]byte(row.ReportJSON), &report) == nil {
		view.Passed = report.Passed
		view.NeedsUser = report.NeedsUser
		view.ContractSource = report.ContractSource
		for i, item := range report.Items {
			view.Items = append(view.Items, CompletionItemView{
				Index:     i,
				ID:        item.ID,
				Label:     item.Label,
				Kind:      item.Kind,
				Pass:      item.Pass,
				NeedsUser: item.NeedsUser,
				Detail:    item.Detail,
			})
		}
		confirmations, confirmErr := store.ListCompletionConfirmations(ctx, taskID, row.RunID)
		if confirmErr != nil {
			view.UserConfirmationError = "读取用户确认失败（系统故障）：" + confirmErr.Error()
		} else if len(confirmations) > 0 {
			byID := make(map[string]CompletionConfirmation, len(confirmations))
			for _, confirmation := range confirmations {
				byID[confirmation.ItemID] = confirmation
			}
			for i := range view.Items {
				if confirmation, ok := byID[view.Items[i].ID]; ok {
					view.Items[i].UserConfirmed = true
					view.Items[i].UserConfirmedNote = confirmation.Note
				}
			}
		}
	}
	// 预算上限跟着那一轮 Run 的契约走；Run 读不到时退回默认值，界面才不会显示 0/0。
	if runID := strings.TrimSpace(row.RunID); runID != "" {
		if run, err := store.WorkflowRunByID(ctx, runID); err == nil && run != nil {
			view.RepairsMax = completionRepairsMaxFor(run)
			task, taskErr := store.GetTask(ctx, taskID)
			if taskErr == nil {
				if usage, ok := s.completionUsage(ctx, task, run); ok {
					view.Usage = &usage
				}
			}
		}
	}
	return view, true, nil
}
