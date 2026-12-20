package kanban

import (
	"context"
	"strings"
	"time"
)

// TaskPendingAsk 是用户列表的白名单投影，不包含执行参数、领取凭据或内部答复。
type TaskPendingAsk struct {
	ID            string               `json:"id"`
	TaskID        string               `json:"task_id"`
	Source        PendingAskSource     `json:"source"`
	Kind          PendingAskKind       `json:"kind"`
	Questions     []PendingAskQuestion `json:"questions,omitempty"`
	ActionSummary string               `json:"action_summary,omitempty"`
	CreatedAt     time.Time            `json:"created_at"`
}

func (l *PendingAskApprovalLifecycle) UserTaskPendingAsks(ctx context.Context, rootID, userID string) (map[string][]TaskPendingAsk, error) {
	out := make(map[string][]TaskPendingAsk)
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(rootID) == "" {
		return out, nil
	}
	store, err := l.storeForRoot(rootID)
	if err != nil {
		return nil, err
	}
	rows, err := store.ListPendingAsks(ctx, PendingAskFilter{RootID: rootID, Status: PendingAskStatusPending})
	if err != nil {
		return nil, err
	}
	now := l.clock()
	for _, a := range rows {
		if a.TaskID == "" || a.Source == PendingAskSourceNode || a.UserID != "" && a.UserID != userID || a.ExpiresAt != nil && !a.ExpiresAt.After(now) {
			continue
		}
		out[a.TaskID] = append(out[a.TaskID], TaskPendingAsk{ID: a.ID, TaskID: a.TaskID, Source: a.Source, Kind: a.Kind, Questions: a.Questions, ActionSummary: a.ActionSummary, CreatedAt: a.CreatedAt})
	}
	return out, nil
}
