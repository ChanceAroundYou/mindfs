package usecase

import (
	"context"
	"testing"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// 没有活会话时（pool 为空 / 会话不存在 / key 为空），入口必须如实返回
// 未中断，让调用方不要假装停止成功去收灯。
func TestInterruptSessionWithoutTurnReportsNoLiveSession(t *testing.T) {
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	if _, err := manager.Create(context.Background(), session.CreateInput{
		Key:   "sess-bg",
		Type:  session.TypeChat,
		Agent: "claude",
		Name:  "background",
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	svc := &Service{Registry: &syncDeltaTestRegistry{root: root, manager: manager}}

	if _, err := svc.InterruptSessionWithoutTurn(context.Background(), root.ID, ""); err == nil {
		t.Fatal("空 session key 必须报错")
	}
	interrupted, err := svc.InterruptSessionWithoutTurn(context.Background(), root.ID, "sess-bg")
	if err != nil {
		t.Fatalf("pool 为空时应安静返回: %v", err)
	}
	if interrupted {
		t.Fatal("没有活会话时不得声称中断成功")
	}
	if _, err := svc.InterruptSessionWithoutTurn(context.Background(), root.ID, "missing"); err == nil {
		t.Fatal("不存在的会话必须把 manager 错误传出去")
	}
}
