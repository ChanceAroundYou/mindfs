package app

// relayService 的节点发布：隧道建起来的那一刻，其他设备应该能在节点表里
// 看到这台边控端，地址是 主控基址 + /relay/<name>。
//
// 这条链路的价值全在「其他设备自动同步到这个访问方式」—— 名字分配、隧道、
// 转发各自都有测试，唯独「发布出去的那条记录写成什么样」没人钉。写错了
// （少了部署前缀、名字用 instance id 而不是主控分配的名字、Remote 没置位）
// 的现象是一句「看不到这台机器」，比崩溃难查得多。

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodes"
)

func newRelayServiceFixture(t *testing.T, relayBase string) (*relayService, *nodes.Store) {
	t.Helper()
	store, err := controlsync.Open(filepath.Join(t.TempDir(), "control_sync.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	nodeStore, err := nodes.NewStoreAt(t.TempDir())
	if err != nil {
		t.Fatalf("nodes.NewStoreAt: %v", err)
	}
	svc, err := newRelayService(store, nodeStore, relayBase)
	if err != nil {
		t.Fatalf("newRelayService: %v", err)
	}
	return svc, nodeStore
}

func TestRelayServiceOnTunnelUpPublishesNodeRecord(t *testing.T) {
	svc, nodeStore := newRelayServiceFixture(t, "https://home.example.com/mindfs")
	svc.OnTunnelUp(context.Background(), "hasee-01", "office-pc", "", "edge")

	list := nodeStore.List()
	if len(list) != 1 {
		t.Fatalf("节点表有 %d 条，want 1：%+v", len(list), list)
	}
	got := list[0]
	const wantRelay = "https://home.example.com/mindfs/relay/office-pc"
	if got.RelayURL != wantRelay {
		t.Fatalf("RelayURL = %q（部署前缀与分配名字都必须带上）", got.RelayURL)
	}
	if got.URL != "" {
		t.Fatalf("relay-only 节点的直连 URL 必须为空，实际 %q", got.URL)
	}
	if got.RouteBase() != wantRelay {
		t.Fatalf("RouteBase() = %q，want relay 兜底 %q", got.RouteBase(), wantRelay)
	}
	if !got.Remote {
		t.Fatal("relay 发布的记录必须是 Remote：跨节点请求不带 user=")
	}
	if got.ID == "relay:hasee-01" || got.ID != "hasee-01" {
		t.Fatalf("ID = %q，应以实例 id 为单位，不再生成 relay:* 第二节点", got.ID)
	}
	if got.InstanceID != "hasee-01" {
		t.Fatalf("InstanceID = %q，want hasee-01", got.InstanceID)
	}
	if got.Name != "office-pc" {
		t.Fatalf("Name = %q，应是主控分配的名字", got.Name)
	}
}

// relay 是同一节点上的兜底通道：已有直连行（同 instanceID）时必须并进去，
// 保留直连 URL、只补 relayUrl，绝不新增第二行。
func TestRelayServiceMergesIntoExistingDirectNode(t *testing.T) {
	svc, nodeStore := newRelayServiceFixture(t, "https://home.example.com/mindfs")
	if _, err := nodeStore.Upsert(nodes.NodeConnection{
		ID:         "node-pc-wsl",
		Name:       "pc-wsl",
		URL:        "https://pc.example.com/mindfs",
		InstanceID: "hasee-01",
		Remote:     true,
	}); err != nil {
		t.Fatalf("seed direct node: %v", err)
	}
	svc.OnTunnelUp(context.Background(), "hasee-01", "office-pc", "", "edge")

	list := nodeStore.List()
	if len(list) != 1 {
		t.Fatalf("relay 应并进既有节点，实际有 %d 行：%+v", len(list), list)
	}
	got := list[0]
	if got.ID != "node-pc-wsl" {
		t.Fatalf("ID = %q，应保留直连行", got.ID)
	}
	if got.URL != "https://pc.example.com/mindfs" {
		t.Fatalf("直连 URL 被覆盖：%q", got.URL)
	}
	if got.RelayURL != "https://home.example.com/mindfs/relay/office-pc" {
		t.Fatalf("RelayURL = %q", got.RelayURL)
	}
	if got.RouteBase() != "https://pc.example.com/mindfs" {
		t.Fatalf("RouteBase() 应直连优先，实际 %q", got.RouteBase())
	}
}

// 没配 relay_base_url 时用「边控端拨进来的那条请求」里看到的对外基址 ——
// 这是常态：主控不需要知道自己叫什么公网域名。
func TestRelayServiceFallsBackToRequestBase(t *testing.T) {
	svc, nodeStore := newRelayServiceFixture(t, "")
	svc.OnTunnelUp(context.Background(), "hasee-01", "office-pc", "https://home.example.com/mindfs", "edge")

	if got := nodeStore.List(); len(got) != 1 || got[0].RelayURL != "https://home.example.com/mindfs/relay/office-pc" {
		t.Fatalf("节点表 = %+v", got)
	}
}

// 两个基址都没有：不发记录（一条明显不对的 URL 比没有更糟），且不能 panic。
func TestRelayServiceSkipsPublishWithoutBase(t *testing.T) {
	svc, nodeStore := newRelayServiceFixture(t, "")
	svc.OnTunnelUp(context.Background(), "hasee-01", "office-pc", "", "edge")
	if got := nodeStore.List(); len(got) != 0 {
		t.Fatalf("没有可用基址却发布了 %+v", got)
	}
}

// 重新上线复用同一条记录（按实例 id 幂等），不产生第二条。
func TestRelayServicePublishIsIdempotentPerInstance(t *testing.T) {
	svc, nodeStore := newRelayServiceFixture(t, "https://home.example.com/mindfs")
	svc.OnTunnelUp(context.Background(), "hasee-01", "office-pc", "", "edge")
	svc.OnTunnelUp(context.Background(), "hasee-01", "office-pc", "", "edge")
	if got := nodeStore.List(); len(got) != 1 {
		t.Fatalf("重复上线后节点表有 %d 条：%+v", len(got), got)
	}
}

// 断开时**保留**记录：删掉等于告诉其他设备「这台机器没了」，而它只是暂时离线。
func TestRelayServiceOnTunnelDownKeepsRecord(t *testing.T) {
	svc, nodeStore := newRelayServiceFixture(t, "https://home.example.com/mindfs")
	svc.OnTunnelUp(context.Background(), "hasee-01", "office-pc", "", "edge")
	svc.OnTunnelDown(context.Background(), "hasee-01")
	if got := nodeStore.List(); len(got) != 1 {
		t.Fatalf("断开后记录被删了：%+v", got)
	}
}

// 改尾名只动 relay 地址，不改节点显示名，也不需要对方重连：转发按 edges 表查名字。
func TestRelayServiceRenamesTailAndUpdatesNodeURL(t *testing.T) {
	svc, nodeStore := newRelayServiceFixture(t, "https://home.example.com/mindfs")
	ctx := context.Background()
	if _, err := svc.store.ObserveEdge(ctx, "pc", time.Now()); err != nil {
		t.Fatal(err)
	}
	svc.OnTunnelUp(ctx, "pc", "edge-pc", "", "edge")

	relayURL, err := svc.RenameRelay(ctx, "pc", "pc-office")
	if err != nil {
		t.Fatalf("RenameRelay: %v", err)
	}
	if relayURL != "https://home.example.com/mindfs/relay/pc-office" {
		t.Fatalf("relayURL = %q", relayURL)
	}
	if edge, err := svc.store.EdgeByRelayName(ctx, "pc-office"); err != nil || edge.InstanceID != "pc" {
		t.Fatalf("按新名字查不到 pc：edge=%+v err=%v", edge, err)
	}
	got := nodeStore.List()
	if len(got) != 1 || got[0].RelayURL != relayURL {
		t.Fatalf("节点表 relay 地址没跟着换：%+v", got)
	}
	if got[0].Name == "pc-office" {
		t.Fatalf("改 relay 尾名不应改节点显示名：%+v", got[0])
	}
}

func TestRelayServiceRenameRejectsInvalidAndUnknown(t *testing.T) {
	svc, _ := newRelayServiceFixture(t, "https://home.example.com/mindfs")
	ctx := context.Background()
	if _, err := svc.RenameRelay(ctx, "ghost", "ghost-office"); !errors.Is(err, controlsync.ErrEdgeNotFound) {
		t.Fatalf("未登记设备 err = %v，want ErrEdgeNotFound", err)
	}
	if _, err := svc.store.ObserveEdge(ctx, "pc", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RenameRelay(ctx, "pc", "Bad Name"); !errors.Is(err, controlsync.ErrRelayNameInvalid) {
		t.Fatalf("非法名字 err = %v，want ErrRelayNameInvalid", err)
	}
}
