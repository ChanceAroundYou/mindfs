package kanban

import (
	"context"
	"database/sql"
	"errors"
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

// UserActionApprovals includes requests without a task or origin session.
// Never expose the executable payload, preconditions or claim tokens.
type UserActionApproval struct {
	TaskPendingAsk
	RootID       string `json:"root_id"`
	SessionKey   string `json:"session_key,omitempty"`
	ActionKind   string `json:"action_kind"`
	ActionReason string `json:"action_reason,omitempty"`
}

func (l *PendingAskApprovalLifecycle) UserActionApprovals(ctx context.Context, userID string) ([]UserActionApproval, error) {
	out := []UserActionApproval{}
	if strings.TrimSpace(userID) == "" {
		return out, nil
	}
	now := l.clock()
	for _, root := range l.rootIDs() {
		store, err := l.storeForRoot(root)
		if err != nil {
			return nil, err
		}
		rows, err := store.ListPendingAsks(ctx, PendingAskFilter{RootID: root, UserID: userID, Source: PendingAskSourceActionGate, Kind: PendingAskKindApproval, Status: PendingAskStatusPending})
		if err != nil {
			return nil, err
		}
		for _, a := range rows {
			if a.UserID != userID || a.ExpiresAt != nil && !a.ExpiresAt.After(now) {
				continue
			}
			out = append(out, UserActionApproval{TaskPendingAsk: TaskPendingAsk{ID: a.ID, TaskID: a.TaskID, Source: a.Source, Kind: a.Kind, ActionSummary: a.ActionSummary, CreatedAt: a.CreatedAt}, RootID: root, SessionKey: a.SessionKey, ActionKind: a.ActionKind, ActionReason: a.ActionReason})
		}
	}
	return out, nil
}

// UserPendingAsk 只补充可见任务的标签，不暴露执行参数。
type UserPendingAsk struct {
	UserActionApproval
	TaskNumber int    `json:"task_number,omitempty"`
	TaskName   string `json:"task_name,omitempty"`
}

func (l *PendingAskApprovalLifecycle) UserPendingAsks(ctx context.Context, userID string) ([]UserPendingAsk, error) {
	out := []UserPendingAsk{}
	if userID == "" {
		return out, nil
	}
	for _, root := range l.rootIDs() {
		store, err := l.storeForRoot(root)
		if err != nil {
			return nil, err
		}
		rows, err := store.ListPendingAsks(ctx, PendingAskFilter{RootID: root, Status: PendingAskStatusPending})
		if err != nil {
			return nil, err
		}
		now := store.clock()
		for _, a := range rows {
			if a.RootID != root || (a.UserID != "" && a.UserID != userID) || (a.ExpiresAt != nil && !a.ExpiresAt.After(now)) {
				continue
			}
			if a.Source == PendingAskSourceActionGate {
				if a.UserID != userID || a.Kind != PendingAskKindApproval {
					continue
				}
			} else if a.TaskID == "" || a.Source == PendingAskSourceNode {
				continue
			}
			item := UserPendingAsk{UserActionApproval: UserActionApproval{TaskPendingAsk: TaskPendingAsk{ID: a.ID, TaskID: a.TaskID, Source: a.Source, Kind: a.Kind, Questions: a.Questions, ActionSummary: a.ActionSummary, CreatedAt: a.CreatedAt}, RootID: root, SessionKey: a.SessionKey, ActionKind: a.ActionKind, ActionReason: a.ActionReason}}
			if a.TaskID != "" {
				err = store.db.QueryRowContext(ctx, `SELECT task_number, name FROM tasks WHERE root_id=? AND id=?`, root, a.TaskID).Scan(&item.TaskNumber, &item.TaskName)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return nil, err
				}
			}
			out = append(out, item)
		}
	}
	return out, nil
}
