package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 活探针端口的测试替身只覆盖 kanban 侧的可选接口断言与失败关闭分支；真实的「当前活
// 回合显式 running」信号由 api 包 TestLCTaskWakeProbe 用真实 StreamHub + 真实会话块
// 验证（不向假 reader 注入 running）。这里 stub 的是探针端口本身，用来钉死 kanban 对
// found/错误/缺失身份的收口，不充当生产信号的证据。

type liveProbeStub struct {
	tool  TaskWakeLiveTool
	found bool
	err   error
}

// liveProbeStub 同时实现两个端口（与生产 routerTranscriptReader 同形）：可作为
// RouterToolCallReplayReader 注入，又能被断言为 TaskWakeLiveToolReader。
func (s *liveProbeStub) ReadCompletedToolCalls(ctx context.Context, rootID, sessionKey string) ([]RouterToolCallBlock, error) {
	return nil, nil
}

func (s *liveProbeStub) ReadRunningToolCall(ctx context.Context, rootID, sessionKey string, now time.Time) (TaskWakeLiveTool, bool, error) {
	return s.tool, s.found, s.err
}

// legacyReplayOnly 只实现 RouterToolCallReplayReader，不实现 TaskWakeLiveToolReader——
// 模拟旧装配/测试假 reader：活探针断言失败，长工具豁免回退到既有路径，行为不变。
type legacyReplayOnly struct{}

func (legacyReplayOnly) ReadCompletedToolCalls(ctx context.Context, rootID, sessionKey string) ([]RouterToolCallBlock, error) {
	return nil, nil
}

func TestTaskWakeLiveToolCurrent(t *testing.T) {
	full := TaskWakeLiveTool{RootID: "root", SessionKey: "s", TurnID: "turn-1", CallID: "call-1", Kind: "execute"}
	cases := []struct {
		name  string
		tool  TaskWakeLiveTool
		found bool
		want  bool
	}{
		{"not found", TaskWakeLiveTool{}, false, false},
		{"found but empty identity", TaskWakeLiveTool{}, true, false},
		{"empty turn", TaskWakeLiveTool{CallID: "call-1", Kind: "execute"}, true, false},
		{"empty call", TaskWakeLiveTool{TurnID: "turn-1"}, true, false},
		{"valid", full, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := taskWakeLiveToolCurrent(c.tool, c.found); got != c.want {
				t.Fatalf("taskWakeLiveToolCurrent(%+v, found=%v) = %v, want %v", c.tool, c.found, got, c.want)
			}
		})
	}
}

func TestServiceTaskWakeLiveRunning(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	valid := TaskWakeLiveTool{RootID: "root", SessionKey: "s", TurnID: "turn-1", CallID: "call-1", Kind: "execute"}

	withReader := func(reader RouterToolCallReplayReader) *Service {
		svc := &Service{}
		svc.SetRouterToolCallReplayReader(reader)
		return svc
	}

	// 空会话失败关闭（即便已装配端口）。
	if withReader(&liveProbeStub{tool: valid, found: true}).taskWakeLiveRunning(ctx, "root", "   ", now) {
		t.Fatal("blank session must not be exempt")
	}
	// 未装配任何 reader。
	if (&Service{}).taskWakeLiveRunning(ctx, "root", "s", now) {
		t.Fatal("no reader must not be exempt")
	}
	// reader 不实现活探针端口（旧装配/假注入路径）→ 断言失败，不豁免。
	if withReader(legacyReplayOnly{}).taskWakeLiveRunning(ctx, "root", "s", now) {
		t.Fatal("replay-only reader must not satisfy TaskWakeLiveToolReader")
	}
	// 实现端口、found=true 且身份齐全 → 豁免。
	if !withReader(&liveProbeStub{tool: valid, found: true}).taskWakeLiveRunning(ctx, "root", "s", now) {
		t.Fatal("current-turn running tool should be exempt")
	}
	// 实现端口、found=false（回合结束/换绑/重启失联）→ 失败关闭。
	if withReader(&liveProbeStub{found: false}).taskWakeLiveRunning(ctx, "root", "s", now) {
		t.Fatal("found=false must fail closed")
	}
	// 实现端口、读取错误 → 失败关闭。
	if withReader(&liveProbeStub{err: errors.New("boom")}).taskWakeLiveRunning(ctx, "root", "s", now) {
		t.Fatal("reader error must fail closed")
	}
	// found=true 但身份缺失 → 不可信，失败关闭。
	if withReader(&liveProbeStub{found: true}).taskWakeLiveRunning(ctx, "root", "s", now) {
		t.Fatal("missing identity must fail closed")
	}
}
