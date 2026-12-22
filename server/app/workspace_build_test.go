package app

import (
	"context"
	"errors"
	"testing"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
)

// stubRepointSession 是 repointSessionService 的桩，只返回预设 error，
// 让 RepointSessionForRouter 的 no-op 判定可测，不必构造真实 usecase.Service。
type stubRepointSession struct {
	err error
}

func (s stubRepointSession) RepointSession(context.Context, usecase.RepointSessionInput) (usecase.RepointSessionOutput, error) {
	return usecase.RepointSessionOutput{}, s.err
}

// TestRepointSessionForRouterTreatsNoOpAsSuccess 钉住 router 端口把「会话已在目标目录」
// 视作 no-op 成功：目标已达成，不该让整条决策 failed（task 185 的 10:22 失败决策就是这条）。
func TestRepointSessionForRouterTreatsNoOpAsSuccess(t *testing.T) {
	r := kanbanSessionRepointer{svc: stubRepointSession{err: usecase.ErrSessionAlreadyInTargetDir}}
	if err := r.RepointSessionForRouter(context.Background(), kanban.SessionRepointInput{RootID: "mindfs"}); err != nil {
		t.Fatalf("no-op repoint should be success for router, got %v", err)
	}
}

// TestRepointSessionForRouterPassesOtherErrors 确认 no-op 判定不误吞其它错误。
func TestRepointSessionForRouterPassesOtherErrors(t *testing.T) {
	other := errors.New("boom")
	r := kanbanSessionRepointer{svc: stubRepointSession{err: other}}
	if err := r.RepointSessionForRouter(context.Background(), kanban.SessionRepointInput{RootID: "mindfs"}); !errors.Is(err, other) {
		t.Fatalf("non-no-op error should pass through, got %v", err)
	}
}
