package mindfs

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/fs"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 1b 执行归属（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 两个节点的设备库互相独立、同名根不在节点间合并；断开主控时已授权的本地
// 计算与观察继续、留言可记录但显示尚未送达、新授权与负责人变更不取得许可也
// 不靠旧缓存；重连后丢回执再补传，按稳定请求号与目标收据只应用一次。
// 项目决定在主控按版本条件写入；本地写入与待转发引用同事务落盘。

var lcLostProjectReceiptErr = errors.New("lc: target applied but receipt was lost")

// lcProjectLink 是模拟可丢包链路的转发通道：把 envelope 交给目标设备库的
// ApplyProjectForward，并可按需在目标已应用后丢掉回执。
type lcProjectLink struct {
	mu              sync.Mutex
	online          bool
	target          *TaskStore
	dropReceiptOnce bool
	calls           []ProjectForwardEnvelope
}

func (l *lcProjectLink) DeliverProjectForward(ctx context.Context, env ProjectForwardEnvelope) (ProjectReceipt, error) {
	l.mu.Lock()
	l.calls = append(l.calls, env)
	online := l.online
	drop := l.dropReceiptOnce
	if drop {
		l.dropReceiptOnce = false
	}
	l.mu.Unlock()
	if !online {
		return ProjectReceipt{}, ErrProjectPrimaryUnavailable
	}
	receipt, err := l.target.ApplyProjectForward(ctx, env)
	if err != nil {
		return ProjectReceipt{}, err
	}
	if drop {
		return ProjectReceipt{}, lcLostProjectReceiptErr
	}
	return receipt, nil
}

func (l *lcProjectLink) ProjectLinkAvailable() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.online
}

func (l *lcProjectLink) setOnline(online bool) {
	l.mu.Lock()
	l.online = online
	l.mu.Unlock()
}

func (l *lcProjectLink) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

// lcOpenOwnershipStore 在独立设备库目录下打开一个节点任务库；每个节点一个目录，
// 不同节点即使根同名也落在两个互不相干的 mindfs-tasks.db 上。
func lcOpenOwnershipStore(t *testing.T, dir string, root fs.RootInfo) *TaskStore {
	t.Helper()
	prev, had := os.LookupEnv(TestTaskDBDirEnv)
	if err := os.Setenv(TestTaskDBDirEnv, dir); err != nil {
		t.Fatalf("set %s: %v", TestTaskDBDirEnv, err)
	}
	store, err := NewTaskStore(root)
	if had {
		_ = os.Setenv(TestTaskDBDirEnv, prev)
	} else {
		_ = os.Unsetenv(TestTaskDBDirEnv)
	}
	if err != nil {
		t.Fatalf("NewTaskStore(%s): %v", dir, err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func lcProjectRef(projectID, nodeID, rootID, instance string, revision int64) projectref.ProjectRef {
	return projectref.ProjectRef{
		ProjectID: projectID, NodeID: nodeID, RootID: rootID,
		RootInstance: instance, Revision: revision,
	}
}

func TestLCProjectOwnership(t *testing.T) {
	ctx := context.Background()

	t.Run("同名根异节点各自留在设备库且引用始终带节点和根", func(t *testing.T) {
		tmp := t.TempDir()
		rootA := fs.NewRootInfo("mindfs", "mindfs", tmp+"/node-a/mindfs")
		rootB := fs.NewRootInfo("mindfs", "mindfs", tmp+"/node-b/mindfs")
		storeA := lcOpenOwnershipStore(t, tmp+"/db-node-a", rootA)
		storeB := lcOpenOwnershipStore(t, tmp+"/db-node-b", rootB)
		if _, err := storeA.CreateTask(ctx, Task{ID: "task-same", RootID: "mindfs", Status: "pending", WorktreeRootID: "mindfs"},
			TaskEvent{ID: "ev-a", TaskID: "task-same", Type: "created"}); err != nil {
			t.Fatalf("CreateTask A: %v", err)
		}
		if _, err := storeB.CreateTask(ctx, Task{ID: "task-same", RootID: "mindfs", Status: "pending", WorktreeRootID: "mindfs"},
			TaskEvent{ID: "ev-b", TaskID: "task-same", Type: "created"}); err != nil {
			t.Fatalf("CreateTask B: %v", err)
		}
		refA := lcProjectRef("proj-a", "node-a", "mindfs", "ri-a", 1)
		refB := lcProjectRef("proj-b", "node-b", "mindfs", "ri-b", 1)
		ownA := NewProjectOwnership(storeA, "node-a", nil)
		ownB := NewProjectOwnership(storeB, "node-b", nil)
		entA, err := ownA.BindProjectEntity(ctx, refA, "task", "task-same")
		if err != nil {
			t.Fatalf("BindProjectEntity A: %v", err)
		}
		entB, err := ownB.BindProjectEntity(ctx, refB, "task", "task-same")
		if err != nil {
			t.Fatalf("BindProjectEntity B: %v", err)
		}
		if entA.NodeID != "node-a" || entA.RootID != "mindfs" || entA.ProjectID != "proj-a" ||
			entB.NodeID != "node-b" || entB.RootID != "mindfs" || entB.ProjectID != "proj-b" {
			t.Fatalf("实体引用丢掉了节点/根: a=%+v b=%+v", entA, entB)
		}
		if entA.ProjectID == entB.ProjectID {
			t.Fatalf("同名根在节点间被合并成同一项目 %q", entA.ProjectID)
		}
		itemsA, err := ownA.ListProjectEntities(ctx, "proj-a")
		if err != nil || len(itemsA) != 1 || itemsA[0].NodeID != "node-a" {
			t.Fatalf("proj-a 实体 = %+v, err=%v", itemsA, err)
		}
		itemsB, err := ownB.ListProjectEntities(ctx, "proj-b")
		if err != nil || len(itemsB) != 1 || itemsB[0].NodeID != "node-b" {
			t.Fatalf("proj-b 实体 = %+v, err=%v", itemsB, err)
		}
		if _, err := storeA.GetTask(ctx, "task-same"); err != nil {
			t.Fatalf("task A missing: %v", err)
		}
		// 跨节点实体归属必须保留节点，不可借同名根写到另一节点。
		if _, err := ownA.BindProjectEntity(ctx, lcProjectRef("proj-a", "node-b", "mindfs", "ri-b", 1), "task", "cross"); err == nil {
			t.Fatal("node-a 接受 node-b 的引用，节点归属未校验")
		}
	})

	t.Run("断开主控保留已授权计算与留言但拒绝新授权和换负责人", func(t *testing.T) {
		tmp := t.TempDir()
		primaryStore := lcOpenOwnershipStore(t, tmp+"/db-primary",
			fs.NewRootInfo("mindfs-primary", "mindfs-primary", tmp+"/primary"))
		workerStore := lcOpenOwnershipStore(t, tmp+"/db-worker",
			fs.NewRootInfo("mindfs", "mindfs", tmp+"/node-a/mindfs"))
		ref := lcProjectRef("proj-a", "node-a", "mindfs", "ri-a", 3)
		link := &lcProjectLink{online: true, target: primaryStore}
		own := NewProjectOwnership(workerStore, "node-a", link)
		_ = own

		if _, err := own.PutProjectOwner(ctx, ref, "router-1", 7); err != nil {
			t.Fatalf("PutProjectOwner: %v", err)
		}
		if err := own.RecordAuthorizedAction(ctx, ref, ProjectAuthorizedAction{ActionID: "act-1", Scope: "compute"}); err != nil {
			t.Fatalf("RecordAuthorizedAction: %v", err)
		}
		if err := own.CheckProjectAction(ctx, ref, "act-1"); err != nil {
			t.Fatalf("在线已授权动作应可执行: %v", err)
		}

		link.setOnline(false)
		obs, err := own.RecordProjectObservation(ctx, ref, ProjectObservation{
			RequestID: "obs-offline", ActionID: "act-1", Summary: "step-1", ResultJSON: `{"step":1}`,
		})
		if err != nil {
			t.Fatalf("断网观察应保留: %v", err)
		}
		if obs.ForwardState != "pending" || obs.Delivered {
			t.Fatalf("断网观察不应显示已送达: %+v", obs)
		}
		msg, err := own.RecordProjectMessage(ctx, ref, ProjectMessage{
			RequestID: "msg-offline", TaskID: "task-1", Body: "断网期间的留言",
		})
		if err != nil {
			t.Fatalf("断网留言应可记录: %v", err)
		}
		if msg.ForwardState != "pending" || msg.Delivered {
			t.Fatalf("断网留言应显示尚未送达: %+v", msg)
		}
		msgs, err := own.ListProjectMessages(ctx, ref)
		if err != nil || len(msgs) != 1 || msgs[0].Delivered || msgs[0].ForwardState != "pending" {
			t.Fatalf("留言列表应显示未送达: %+v err=%v", msgs, err)
		}
		if err := own.CheckProjectAction(ctx, ref, "act-1"); err != nil {
			t.Fatalf("断网时已授权计算应继续: %v", err)
		}

		// 新授权与换负责人即使在本地有旧缓存，也不能离线生效。
		if _, err := own.RequestProjectActionAuthorization(ctx, ref, ProjectActionRequest{
			RequestID: "act-req-2", ActionID: "act-2", Scope: "deploy",
		}); !errors.Is(err, ErrProjectPrimaryUnavailable) {
			t.Fatalf("断网新授权应报 primary unavailable, got %v", err)
		}
		if err := own.CheckProjectAction(ctx, ref, "act-2"); !errors.Is(err, ErrProjectActionNotAuthorized) {
			t.Fatalf("断网新动作不得生效: %v", err)
		}
		if _, err := own.RequestProjectOwnerChange(ctx, ref, ProjectOwnerChange{
			RequestID: "owner-req-2", OwnerID: "router-2",
		}); !errors.Is(err, ErrProjectPrimaryUnavailable) {
			t.Fatalf("断网换负责人应报 primary unavailable, got %v", err)
		}
		owner, ok, err := own.ProjectOwner(ctx, "proj-a")
		if err != nil || !ok || owner.OwnerID != "router-1" {
			t.Fatalf("断网不得另选 Router: owner=%+v ok=%v err=%v", owner, ok, err)
		}

		// 明确停止：离线目标只记未确认，不能报已停；可达目标就地验权后才确认。
		unconfirmed, err := own.RequestProjectStop(ctx, ref, ProjectStopRequest{
			RequestID: "stop-offline", ActionID: "act-1",
			TargetNodeID: "node-b", TargetRootID: "mindfs", Reachable: false,
		})
		if err != nil {
			t.Fatalf("RequestProjectStop offline: %v", err)
		}
		if unconfirmed.Confirmed || unconfirmed.State != "unconfirmed" {
			t.Fatalf("离线目标不得报已停: %+v", unconfirmed)
		}
		if status, err := own.ProjectStopStatus(ctx, "stop-offline"); err != nil || status.Confirmed {
			t.Fatalf("offline stop status = %+v, %v", status, err)
		}
		if err := own.CheckProjectAction(ctx, ref, "act-1"); err != nil {
			t.Fatalf("未确认的离线停止不应误停本地动作: %v", err)
		}
		// 可达的目标节点就地核对引用后才落确认停止，并挡住该动作。
		targetRef := lcProjectRef("proj-b", "node-b", "mindfs", "ri-b", 2)
		targetOwn := NewProjectOwnership(workerStore, "node-b", nil)
		if _, err := targetOwn.RequestProjectStop(ctx, targetRef, ProjectStopRequest{
			RequestID: "stop-wrong-node", ActionID: "act-b",
			TargetNodeID: "node-x", TargetRootID: "mindfs", Reachable: true,
		}); !errors.Is(err, ErrProjectTargetMismatch) {
			t.Fatalf("目标节点不匹配应拒绝, got %v", err)
		}
		if err := targetOwn.RecordAuthorizedAction(ctx, targetRef, ProjectAuthorizedAction{ActionID: "act-b", Scope: "compute"}); err != nil {
			t.Fatalf("RecordAuthorizedAction B: %v", err)
		}
		confirmed, err := targetOwn.RequestProjectStop(ctx, targetRef, ProjectStopRequest{
			RequestID: "stop-reachable", ActionID: "act-b",
			TargetNodeID: "node-b", TargetRootID: "mindfs", Reachable: true,
		})
		if err != nil {
			t.Fatalf("RequestProjectStop reachable: %v", err)
		}
		if !confirmed.Confirmed || confirmed.State != "confirmed" {
			t.Fatalf("可达目标应就地确认停止: %+v", confirmed)
		}
		if err := targetOwn.CheckProjectAction(ctx, targetRef, "act-b"); !errors.Is(err, ErrProjectActionStopped) {
			t.Fatalf("已确认停止的动作应被拒, got %v", err)
		}
	})

	t.Run("重连丢回执按稳定请求号只补传一次", func(t *testing.T) {
		tmp := t.TempDir()
		primaryStore := lcOpenOwnershipStore(t, tmp+"/db-primary",
			fs.NewRootInfo("mindfs-primary", "mindfs-primary", tmp+"/primary"))
		workerStore := lcOpenOwnershipStore(t, tmp+"/db-worker",
			fs.NewRootInfo("mindfs", "mindfs", tmp+"/node-a/mindfs"))
		ref := lcProjectRef("proj-a", "node-a", "mindfs", "ri-a", 1)
		link := &lcProjectLink{online: false, target: primaryStore}
		own := NewProjectOwnership(workerStore, "node-a", link)

		if _, err := own.RecordProjectMessage(ctx, ref, ProjectMessage{
			RequestID: "msg-reconnect", TaskID: "task-1", Body: "补传一次",
		}); err != nil {
			t.Fatalf("RecordProjectMessage: %v", err)
		}
		if _, err := own.FlushProjectForwards(ctx, "proj-a"); !errors.Is(err, ErrProjectPrimaryUnavailable) {
			t.Fatalf("断网 flush 应报 primary unavailable, got %v", err)
		}
		if link.callCount() != 0 {
			t.Fatalf("断网时不应调用链路: %d", link.callCount())
		}

		// 重连：目标已应用但回执丢失；发送端保持 pending，下次重传沿用同一请求号。
		link.setOnline(true)
		link.mu.Lock()
		link.dropReceiptOnce = true
		link.mu.Unlock()
		first, err := own.FlushProjectForwards(ctx, "proj-a")
		if !errors.Is(err, lcLostProjectReceiptErr) {
			t.Fatalf("第一次补传应回丢回执错误, result=%+v err=%v", first, err)
		}
		if first.Delivered != 0 || first.Pending != 1 {
			t.Fatalf("丢回执后不应标 delivered: %+v", first)
		}
		msgs, err := own.ListProjectMessages(ctx, ref)
		if err != nil || len(msgs) != 1 || msgs[0].Delivered {
			t.Fatalf("丢回执后留言仍应显示未送达: %+v err=%v", msgs, err)
		}
		// 第二遍同一请求号补传，拿到原收据并落 delivered。
		second, err := own.FlushProjectForwards(ctx, "proj-a")
		if err != nil || second.Delivered != 1 || second.Pending != 0 {
			t.Fatalf("重连补传结果 = %+v err=%v", second, err)
		}
		if link.callCount() != 2 {
			t.Fatalf("补传次数 = %d, want 2 (首次丢回执 + 一次重传)", link.callCount())
		}
		msgs, err = own.ListProjectMessages(ctx, ref)
		if err != nil || len(msgs) != 1 || !msgs[0].Delivered || msgs[0].ForwardState != "delivered" {
			t.Fatalf("补传成功后留言应显示已送达: %+v err=%v", msgs, err)
		}
		// 第三遍不得再发；目标只应用一次。
		third, err := own.FlushProjectForwards(ctx, "proj-a")
		if err != nil || third.Delivered != 0 || third.Pending != 0 {
			t.Fatalf("已送达后再次 flush = %+v err=%v", third, err)
		}
		if link.callCount() != 2 {
			t.Fatalf("已送达后不应重发: calls=%d", link.callCount())
		}
		receipts, err := primaryStore.ListProjectReceipts(ctx, "proj-a")
		if err != nil || len(receipts) != 1 || receipts[0].RequestID != "msg-reconnect" {
			t.Fatalf("目标收据应只有一条: %+v err=%v", receipts, err)
		}
		// 同一请求号不同内容必须拒绝。
		bad := ProjectForwardEnvelope{
			RequestID: "msg-reconnect", ProjectID: "proj-a", NodeID: "node-a",
			RootID: "mindfs", RootInstance: "ri-a", Revision: 1,
			Kind: "message", PayloadJSON: `{"body":"换内容"}`, CreatedAt: time.Now().UTC(),
		}
		if _, err := primaryStore.ApplyProjectForward(ctx, bad); !errors.Is(err, ErrProjectRequestConflict) {
			t.Fatalf("同号不同内容应拒, got %v", err)
		}
	})

	t.Run("决定版本条件写入与本地事务待转发引用", func(t *testing.T) {
		tmp := t.TempDir()
		primaryStore := lcOpenOwnershipStore(t, tmp+"/db-primary",
			fs.NewRootInfo("mindfs-primary", "mindfs-primary", tmp+"/primary"))
		workerStore := lcOpenOwnershipStore(t, tmp+"/db-worker",
			fs.NewRootInfo("mindfs", "mindfs", tmp+"/node-a/mindfs"))
		ref := lcProjectRef("proj-a", "node-a", "mindfs", "ri-a", 1)
		primary := NewProjectOwnership(primaryStore, "primary", nil)

		first, err := primary.WriteProjectDecision(ctx, ref, ProjectDecisionWrite{
			RequestID: "dec-req-1", DecisionID: "d-1", ExpectedVersion: 0,
			Kind: "dispatch", PayloadJSON: `{"goal":"step1"}`,
		})
		if err != nil {
			t.Fatalf("WriteProjectDecision first: %v", err)
		}
		if first.Version != 1 {
			t.Fatalf("首个决定版本 = %d, want 1", first.Version)
		}
		repeat, err := primary.WriteProjectDecision(ctx, ref, ProjectDecisionWrite{
			RequestID: "dec-req-1", DecisionID: "d-1", ExpectedVersion: 0,
			Kind: "dispatch", PayloadJSON: `{"goal":"step1"}`,
		})
		if err != nil || repeat.Version != 1 {
			t.Fatalf("同请求重放应幂等返回版本 1: %+v err=%v", repeat, err)
		}
		if _, err := primary.WriteProjectDecision(ctx, ref, ProjectDecisionWrite{
			RequestID: "dec-req-2", DecisionID: "d-2", ExpectedVersion: 0,
			Kind: "dispatch", PayloadJSON: `{"goal":"stale"}`,
		}); !errors.Is(err, ErrProjectDecisionVersionConflict) {
			t.Fatalf("过期版本写入应被拒, got %v", err)
		}
		second, err := primary.WriteProjectDecision(ctx, ref, ProjectDecisionWrite{
			RequestID: "dec-req-3", DecisionID: "d-3", ExpectedVersion: 1,
			Kind: "dispatch", PayloadJSON: `{"goal":"step2"}`,
		})
		if err != nil || second.Version != 2 {
			t.Fatalf("按版本条件写入第二决定 = %+v err=%v", second, err)
		}
		if v, err := primary.ProjectDecisionVersion(ctx, "proj-a"); err != nil || v != 2 {
			t.Fatalf("ProjectDecisionVersion = %d err=%v, want 2", v, err)
		}

		// Owner history appends at the transaction's current head, while exact
		// request replay retains its original immutable decision.
		ownerReq := ProjectDecisionWrite{RequestID: "owner-append", DecisionID: "owner-d", ExpectedVersion: 0, Kind: "owner", PayloadJSON: `{"goal":"original"}`}
		appended, err := primary.appendProjectDecision(ctx, ref, ownerReq)
		if err != nil || appended.Version != 3 {
			t.Fatalf("owner append = %+v err=%v, want version 3", appended, err)
		}
		replayed, err := primary.appendProjectDecision(ctx, ref, ownerReq)
		if err != nil || replayed.Version != appended.Version {
			t.Fatalf("owner replay = %+v err=%v", replayed, err)
		}
		ownerReq.PayloadJSON = `{"goal":"changed"}`
		if _, err := primary.appendProjectDecision(ctx, ref, ownerReq); !errors.Is(err, ErrProjectRequestConflict) {
			t.Fatalf("changed replay must conflict: %v", err)
		}

		// 本地写入与待转发引用同事务：观察先占了请求号，再拿同号写留言应失败，
		// 且不得留下半条留言或第二条待转发引用。
		own := NewProjectOwnership(workerStore, "node-a", nil)
		if _, err := own.RecordProjectObservation(ctx, ref, ProjectObservation{
			RequestID: "req-atomic", ActionID: "act-1", Summary: "ok",
		}); err != nil {
			t.Fatalf("RecordProjectObservation: %v", err)
		}
		if _, err := own.RecordProjectMessage(ctx, ref, ProjectMessage{
			RequestID: "req-atomic", TaskID: "task-1", Body: "不应落库",
		}); !errors.Is(err, ErrProjectRequestConflict) {
			t.Fatalf("复用请求号写不同内容应冲突, got %v", err)
		}
		msgs, err := own.ListProjectMessages(ctx, ref)
		if err != nil || len(msgs) != 0 {
			t.Fatalf("冲突事务不得留下留言行: %+v err=%v", msgs, err)
		}
		forwards, err := own.ListProjectForwards(ctx, "proj-a")
		if err != nil || len(forwards) != 1 || forwards[0].RequestID != "req-atomic" || forwards[0].Kind != "observation" {
			t.Fatalf("冲突后待转发引用应只剩原观察: %+v err=%v", forwards, err)
		}
	})
}
