package controlsync

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// fakeConn 是只用来占位的 net.Conn：hub 只关心「有没有一条连接」，
// 不做读写。Close 会被记录，用来验证池子清空确实关掉了空闲通道。
type fakeConn struct {
	closed bool
}

func (c *fakeConn) Read([]byte) (int, error)         { return 0, errors.New("not implemented") }
func (c *fakeConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *fakeConn) Close() error                     { c.closed = true; return nil }
func (c *fakeConn) LocalAddr() net.Addr              { return fakeAddr{} }
func (c *fakeConn) RemoteAddr() net.Addr             { return fakeAddr{} }
func (c *fakeConn) SetDeadline(time.Time) error      { return nil }
func (c *fakeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *fakeConn) SetWriteDeadline(time.Time) error { return nil }

type fakeAddr struct{}

func (fakeAddr) Network() string { return "fake" }
func (fakeAddr) String() string  { return "fake" }

// 没有登记隧道时必须是 offline，而不是「等一会儿」—— 前者是「这台机器关机了」，
// 后者是「它跟不上」。前端对两者的处理不同（前者标红并给出地址，后者提示重试）。
func TestRelayHubAcquireUnknownEdgeIsOffline(t *testing.T) {
	h := NewRelayHub()
	_, err := h.Acquire(context.Background(), "hasee")
	if !errors.Is(err, ErrRelayOffline) {
		t.Fatalf("err = %v，want ErrRelayOffline", err)
	}
}

// 隧道在、但池子里一条空闲通道都没有 → busy（不是 offline）。这条区分决定了
// 前端文案：offline 说「机器不在线」，busy 说「连接被占满」。
func TestRelayHubAcquireEmptyPoolIsBusy(t *testing.T) {
	h := NewRelayHub()
	if _, err := h.Register("hasee", "hasee", 1); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := h.Acquire(ctx, "hasee")
	if !errors.Is(err, ErrRelayBusy) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v，want ErrRelayBusy 或 ctx 超时", err)
	}
}

// 借出去的通道必须就是交进来的那一条：relay 的一条数据通道只服务一次请求，
// 中间若被换掉，请求会跑到一个没人回应的连接上。
func TestRelayHubAttachThenAcquireHandsOverSameConn(t *testing.T) {
	h := NewRelayHub()
	if _, err := h.Register("hasee", "hasee", 2); err != nil {
		t.Fatalf("register: %v", err)
	}
	conn := &fakeConn{}
	if !h.Attach("hasee", conn) {
		t.Fatal("attach 返回 false，池子明明有空位")
	}
	got, err := h.Acquire(context.Background(), "hasee")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if got != conn {
		t.Fatalf("借到的不是交进去的那条连接")
	}
	// 借走之后池子空了：再来一次应该等不到（busy）。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := h.Acquire(ctx, "hasee"); err == nil {
		t.Fatal("同一条通道被借了两次")
	}
}

// 空闲太久的数据通道可能已经被对端/中间层关掉，而主控读不到关闭事件。
// Acquire 必须丢掉过期连接，不能把它交给请求去撞 502。
func TestRelayHubAcquireDiscardsExpiredIdleConn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewRelayHub()
		h.idleTTL = 5 * time.Millisecond
		if _, err := h.Register("hasee", "hasee", 2); err != nil {
			t.Fatalf("register: %v", err)
		}
		stale := &fakeConn{}
		if !h.Attach("hasee", stale) {
			t.Fatal("stale attach 失败")
		}
		time.Sleep(10 * time.Millisecond)
		fresh := &fakeConn{}
		if !h.Attach("hasee", fresh) {
			t.Fatal("fresh attach 失败")
		}
		got, err := h.Acquire(context.Background(), "hasee")
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		if got != fresh {
			t.Fatal("借到了过期通道，应该先丢弃它再取新通道")
		}
		if !stale.closed {
			t.Fatal("过期通道没有关闭")
		}
	})
}

// 池满时 Attach 必须返回 false，让调用方关掉多余的那条 —— 否则边控端会
// 一直白拨连接，而主控这边静默丢弃。
func TestRelayHubAttachRejectsWhenPoolFull(t *testing.T) {
	h := NewRelayHub()
	if _, err := h.Register("hasee", "hasee", 1); err != nil {
		t.Fatalf("register: %v", err)
	}
	if !h.Attach("hasee", &fakeConn{}) {
		t.Fatal("第一条通道应被收下")
	}
	if h.Attach("hasee", &fakeConn{}) {
		t.Fatal("池子只有 1 个位置，第二条应被拒绝")
	}
}

// HasRoom 必须在升级**之前**就能回答「还收不收得下」。它想错的方向决定两种故障：
// 该 false 却 true → 边控端拿到 101 再被关掉（热循环）；该 true 却 false →
// 池子永远停在半空（并发被白白压掉一半）。
func TestRelayHubHasRoom(t *testing.T) {
	h := NewRelayHub()
	if h.HasRoom("hasee") {
		t.Fatal("未登记的实例不该有空位")
	}
	pool, err := h.Register("hasee", "hasee", 2)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if !h.HasRoom("hasee") {
		t.Fatal("新建的池子应有空位")
	}
	if !h.Attach("hasee", &fakeConn{}) || !h.Attach("hasee", &fakeConn{}) {
		t.Fatal("两条通道都该被收下")
	}
	if h.HasRoom("hasee") {
		t.Fatal("池子已满却仍报告有空位")
	}
	h.Unregister(pool)
	if h.HasRoom("hasee") {
		t.Fatal("注销后不该有空位")
	}
}

// 重连时 Register 替换旧隧道，旧池里的空闲通道必须被关掉：
// 对端已经不读它们了，留着只会让请求被派到死连接上。
func TestRelayHubRegisterReplacesAndClosesOldPool(t *testing.T) {
	h := NewRelayHub()
	if _, err := h.Register("hasee", "hasee", 2); err != nil {
		t.Fatalf("register: %v", err)
	}
	old := &fakeConn{}
	h.Attach("hasee", old)

	if _, err := h.Register("hasee", "hasee", 2); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	if !old.closed {
		t.Fatal("旧池里的空闲通道没被关掉")
	}
	// 新池是空的：旧连接不该被算作新隧道的容量。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := h.Acquire(ctx, "hasee"); err == nil {
		t.Fatal("重连后借到了旧隧道的连接")
	}
}

// Unregister 只清自己那条：旧连接延迟清理时，不能把重连后的新隧道一起带走。
func TestRelayHubUnregisterIgnoresStaleEdge(t *testing.T) {
	h := NewRelayHub()
	old, err := h.Register("hasee", "hasee", 1)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := h.Register("hasee", "hasee", 1); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	h.Unregister(old)
	if !h.Online("hasee") {
		t.Fatal("旧连接的延迟清理把新隧道一起注销了")
	}
}

func TestRelayHubUnregisterRemovesLiveEdge(t *testing.T) {
	h := NewRelayHub()
	edge, err := h.Register("hasee", "hasee", 1)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	conn := &fakeConn{}
	h.Attach("hasee", conn)
	h.Unregister(edge)
	if h.Online("hasee") {
		t.Fatal("注销后仍报告在线")
	}
	if !conn.closed {
		t.Fatal("注销时没有关掉空闲通道")
	}
	if _, err := h.Acquire(context.Background(), "hasee"); !errors.Is(err, ErrRelayOffline) {
		t.Fatalf("err = %v，want ErrRelayOffline", err)
	}
}

// 池子满了但里面全是过期通道时，HasRoom 必须先把它们清掉再回答，而不是让
// 边控端的重拨一直撞 429。2026-12-10 的现场：nginx 在附着后整 60 分钟掐断
// 空闲数据通道，主控收不到关闭事件，8 条死连接占满池子两小时，边控端每 5 秒
// 重拨 8 次，全部 429。
func TestRelayHubHasRoomPrunesExpiredFullPool(t *testing.T) {
	h := NewRelayHub()
	edge := h.seedEdgeForTest("hasee", 2)
	a, b := &fakeConn{}, &fakeConn{}
	edge.idle <- relayIdleConn{conn: a, since: time.Now().Add(-2 * time.Hour)}
	edge.idle <- relayIdleConn{conn: b, since: time.Now().Add(-2 * time.Hour)}
	if !h.HasRoom("hasee") {
		t.Fatal("过期通道清掉后应报告有空位")
	}
	if !a.closed || !b.closed {
		t.Fatal("过期通道没有被关闭")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := h.Acquire(ctx, "hasee"); err == nil {
		t.Fatal("过期通道被当作可用通道借出去了")
	}
}

// 清扫不能误伤还新鲜的通道：池满时若把健康的也一起换掉，边控端会周期性
// 重拨，重新引入握手风暴。
func TestRelayHubHasRoomKeepsFreshConnsWhenPruning(t *testing.T) {
	h := NewRelayHub()
	edge := h.seedEdgeForTest("hasee", 2)
	stale, fresh := &fakeConn{}, &fakeConn{}
	edge.idle <- relayIdleConn{conn: stale, since: time.Now().Add(-2 * time.Hour)}
	edge.idle <- relayIdleConn{conn: fresh, since: time.Now()}
	if !h.HasRoom("hasee") {
		t.Fatal("清掉过期通道后应报告有空位")
	}
	if !stale.closed {
		t.Fatal("过期通道没有关闭")
	}
	if fresh.closed {
		t.Fatal("新鲜通道被误关，清扫范围过大")
	}
	got, err := h.Acquire(context.Background(), "hasee")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if got != fresh {
		t.Fatal("借到的不是保留下来的新鲜通道")
	}
}

// seedEdgeForTest 直接登记一条隧道并塞入指定容量的空池，绕开真实的
// WebSocket 升级。时间戳由调用方给，避免用 sleep 制造过期状态。
func (h *RelayHub) seedEdgeForTest(instanceID string, capacity int) *relayEdge {
	edge := &relayEdge{
		instanceID: instanceID,
		name:       instanceID,
		idle:       make(chan relayIdleConn, capacity),
		tunnelAt:   time.Now(),
		idleTTL:    defaultRelayIdleTTL,
		commands:   newRelayCommands(),
	}
	h.edges[instanceID] = edge
	return edge
}

// 没登记就 Attach 必须失败：否则一条数据通道会挂在无处可用的池子里。
func TestRelayHubAttachBeforeRegisterFails(t *testing.T) {
	h := NewRelayHub()
	if h.Attach("hasee", &fakeConn{}) {
		t.Fatal("没有控制通道时不该收下数据通道")
	}
}

func TestRelayHubOnlineNamesSorted(t *testing.T) {
	h := NewRelayHub()
	for _, name := range []string{"zebra", "alpha"} {
		if _, err := h.Register(name, name, 1); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	names := h.OnlineNames()
	if len(names) != 2 || names[0] != "alpha" || names[1] != "zebra" {
		t.Fatalf("names = %v，want [alpha zebra]", names)
	}
}

// ---- 名字规则 ----

// 名字会出现在 URL 路径的一段里。点、大写、下划线、中文都不能放行：
// 点会和 ".." 混淆，大写会让大小写敏感/不敏感两种解析打起来。
func TestValidRelayName(t *testing.T) {
	valid := []string{"hasee", "pc-win", "a", "edge-01", "relay-8f3a1c2b"}
	for _, n := range valid {
		if !ValidRelayName(n) {
			t.Errorf("ValidRelayName(%q) = false，应为 true", n)
		}
	}
	invalid := []string{"", "-", "a-", "-a", "Hasee", "ha_see", "ha.see", "hasee/", "中文",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} // 33 字符
	for _, n := range invalid {
		if ValidRelayName(n) {
			t.Errorf("ValidRelayName(%q) = true，应为 false", n)
		}
	}
}

func TestSlugRelayName(t *testing.T) {
	cases := map[string]string{
		"hasee":            "hasee",
		"PC-HOME":          "pc-home",
		"pc_home.local":    "pc-home-local",
		"  Hasee Office  ": "hasee-office",
		"---":              "",
		"中文":               "",
		"a--b":             "a-b",
		"x":                "x",
	}
	for in, want := range cases {
		if got := SlugRelayName(in); got != want {
			t.Errorf("SlugRelayName(%q) = %q，want %q", in, got, want)
		}
	}
}

// 名字分配的四条规则，顺序不能换。
func TestAssignRelayName(t *testing.T) {
	taken := map[string]string{"bob": "other-machine"}

	// 1. 已有名字且没被别人占着 → 原样保留，不管候选名想要什么。
	if got := AssignRelayName("hasee", "wanted", "hasee-id", taken); got != "hasee" {
		t.Errorf("已有名字应保留，got %q", got)
	}
	// 2. 候选名空闲 → 用它（此时没有已有名字）。
	if got := AssignRelayName("", "office-pc", "hasee-id", taken); got != "office-pc" {
		t.Errorf("候选名空闲应用它，got %q", got)
	}
	// 2b. 已有名字被别的机器占着 → 不能抢，回到候选名。
	if got := AssignRelayName("bob", "office-pc", "hasee-id", taken); got != "office-pc" {
		t.Errorf("被占用的已有名字不能抢，got %q", got)
	}
	// 3. 候选名也被占 → 追加 instance 短后缀。
	got := AssignRelayName("", "bob", "hasee-id", taken)
	if got == "bob" || !ValidRelayName(got) {
		t.Errorf("冲突时应加后缀，got %q", got)
	}
	// 4. 候选名非法 → 先 slug，再分配。
	if got := AssignRelayName("", "Office PC", "hasee-id", taken); got != "office-pc" {
		t.Errorf("非法候选名应先 slug，got %q", got)
	}
	// 空候选名 → 兜底 edge。
	if got := AssignRelayName("", "", "hasee-id", taken); got != "edge" {
		t.Errorf("空候选名应兜底 edge，got %q", got)
	}
	// 自己的名字不算冲突（重连必须回到同一个地址）。
	if got := AssignRelayName("bob", "", "other-machine", taken); got != "bob" {
		t.Errorf("自己占着的名字应原样保留，got %q", got)
	}
}

// 同一台机器重复分配必须稳定：地址一旦发出去，其他设备的节点表里就存着它。
func TestAssignRelayNameIsIdempotentForSameInstance(t *testing.T) {
	taken := map[string]string{}
	first := AssignRelayName("", "office-pc", "hasee-id", taken)
	taken[first] = "hasee-id"
	for i := 0; i < 5; i++ {
		if got := AssignRelayName(first, "office-pc", "hasee-id", taken); got != first {
			t.Fatalf("第 %d 次分配漂移了：%q → %q", i, first, got)
		}
	}
}

// 中文主机名（slug 为空）且候选名被占时，兜底名必须仍然合法。
//
// 现场故障：hasee 重装后 instance_id 变成中文主机名，候选名 hasee 被旧 edges
// 记录占着，兜底拼出 "relay-"（尾部连字符）——非法名字被发布成节点地址，
// splitRelayPath 拒绝解析，所有经主控转发的请求恒 404。
func TestAssignRelayNameFallbackIsValidForNonASCIIInstanceID(t *testing.T) {
	const instanceID = "粘粘包的大贼船"
	if got := SlugRelayName(instanceID); got != "" {
		t.Fatalf("前提变了：中文主机名的 slug 不再是空串（%q）", got)
	}
	taken := map[string]string{"hasee": "hasee", "pc": "pc", "edge": "pc-wsl", "relay-": "old"}
	got := AssignRelayName("", "hasee", instanceID, taken)
	if !ValidRelayName(got) {
		t.Fatalf("兜底名字非法：%q", got)
	}
	if owner, ok := taken[got]; ok && owner != instanceID {
		t.Fatalf("分配到了别人占用的名字 %q（owner=%s）", got, owner)
	}
	taken[got] = instanceID
	if again := AssignRelayName(got, "hasee", instanceID, taken); again != got {
		t.Fatalf("重复分配漂移：%q → %q", got, again)
	}
}

// 候选名本身 slug 后也只剩空（中文节点名）时，后缀仍然要来自哈希且合法。
func TestAssignRelayNameNonASCIICandidateFallsBackToValidName(t *testing.T) {
	taken := map[string]string{"edge": "pc-wsl"}
	got := AssignRelayName("", "粘粘包的大贼船", "粘粘包的大贼船", taken)
	if !ValidRelayName(got) {
		t.Fatalf("候选名与 instance id 都不可 slug 时返回了非法名字：%q", got)
	}
	if got == "edge" {
		t.Fatalf("edge 已被占用，不该返回 %q", got)
	}
}
