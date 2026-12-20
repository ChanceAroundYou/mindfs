package usecase

// I-1 修复的针对性测试：多个 RunflowNode 绑定同一 Session 时，取消/打断必须只作用于
// 目标节点自己那一轮，不能按「此刻活跃的那一轮」误伤兄弟节点。
//
// 机制：registerActiveTurn 登记回合时带上 owner（workflow 节点 = RunflowNode ID，
// 用户聊天 = 空）；CancelSessionTurnInput.TargetOwner 非空时，活跃回合 owner
// 对不上就按 stale 丢弃——与 TargetTurnID 钉住是两条独立的闸门。

import (
	"context"
	"testing"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func newOwnerTestRegistry(t *testing.T) (rootfs.RootInfo, *Service, *fakeUsecaseAgentSession) {
	t.Helper()
	rootDir := t.TempDir()
	root := rootfs.NewRootInfo("mindfs", "mindfs", rootDir)
	manager := session.NewManager(root)
	svc := Service{Registry: &commandTestRegistry{root: root, manager: manager}}
	return root, &svc, &fakeUsecaseAgentSession{}
}

// registerOwnedTransientTurn 登记一轮并挂上假会话：取消走 transient 路径，
// 不需要 manager 里真有这条会话（与 session_turn_registry_test.go 同型）。
func registerOwnedTransientTurn(t *testing.T, root rootfs.RootInfo, key, owner string, turnCtx context.Context, cancel context.CancelFunc, fake *fakeUsecaseAgentSession) uint64 {
	t.Helper()
	id := registerActiveTurn(root.ID, key, cancel, owner)
	setActiveTurnSession(root.ID, key, fake)
	return id
}

func TestCancelSessionTurnTargetOwnerOnlyHitsOwnTurn(t *testing.T) {
	root, service, _ := newOwnerTestRegistry(t)
	const sessionKey = "transient-owner-pin-shared"

	turnCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 兄弟节点 node-B 的回合在跑。
	id := registerActiveTurn(root.ID, sessionKey, cancel, "node-B")
	defer unregisterActiveTurn(root.ID, sessionKey, id)

	// 取消 node-A：owner 对不上，必须丢弃，node-B 的回合不能被掐。
	if err := service.CancelSessionTurn(context.Background(), CancelSessionTurnInput{
		RootID: root.ID, Key: sessionKey, TargetOwner: "node-A",
	}); err != nil {
		t.Fatalf("CancelSessionTurn(node-A): %v", err)
	}
	if turnCtx.Err() != nil {
		t.Fatal("sibling node-B turn was cancelled by node-A's cancel")
	}
	// 取消 node-B：owner 对上，必须落地。
	if err := service.CancelSessionTurn(context.Background(), CancelSessionTurnInput{
		RootID: root.ID, Key: sessionKey, TargetOwner: "node-B",
	}); err != nil {
		t.Fatalf("CancelSessionTurn(node-B): %v", err)
	}
	if turnCtx.Err() == nil {
		t.Fatal("node-B's own turn was not cancelled")
	}
}

func TestCancelSessionTurnTargetOwnerDropsUnownedTurn(t *testing.T) {
	root, service, _ := newOwnerTestRegistry(t)
	const sessionKey = "transient-owner-unowned-shared"

	turnCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 用户直聊的回合（owner 为空）：节点取消不能替用户停聊天。
	fake := &fakeUsecaseAgentSession{}
	id := registerOwnedTransientTurn(t, root, sessionKey, "", turnCtx, cancel, fake)
	defer unregisterActiveTurn(root.ID, sessionKey, id)

	if err := service.CancelSessionTurn(context.Background(), CancelSessionTurnInput{
		RootID: root.ID, Key: sessionKey, TargetOwner: "node-A",
	}); err != nil {
		t.Fatalf("CancelSessionTurn: %v", err)
	}
	if turnCtx.Err() != nil {
		t.Fatal("user chat turn was cancelled by a node cancel")
	}
}
