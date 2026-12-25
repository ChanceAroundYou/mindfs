package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// TestLCTaskWakeProbe 用真实 routerTranscriptReader + 真实 StreamHub + 真实临时会话
// 管理器验证长工具活探针（G-WTQ 第十二批隔离试点）。
//
// 与旧长工具豁免用例的区别：这里不向假 replay reader 注入 running。running 来自真实
// 当前回合 StreamHub 事件，另留落盘孤儿作反例；时钟用可控的 at 推进，不 sleep。证明：
//   - 开始：当前活回合里明确 running 的长工具被探针找到（可豁免）；
//   - 完成：同 (seq,pos) 更高 revision 的 complete 取代 running 后不再报在飞；
//   - 旧回合/换绑：上一回合遗留的 running 块 MindFSID 不等于当前 hub 回合，不续期；
//   - 连续读取：当前回合反复完成 read、hub 静默心跳并推进时间，都不产生/续期豁免；
//   - 结束/重启失联：hub 内存活态丢失即失败关闭，不回退磁盘 stale running；重启后只
//     信任新回合里真实出现的 running 工具（恢复核查），旧孤儿仍不被信任。
func TestLCTaskWakeProbe(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := mkdirAllForSessionNaming(projectPath); err != nil {
		t.Fatal(err)
	}
	root, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry, roots: map[string]*RootContext{root.ID: {Root: root}}}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Probe"})
	if err != nil {
		t.Fatal(err)
	}
	key := created.Key

	hub := app.GetSessionStreamHub()
	reader := routerTranscriptReader{app: app}
	// 假时钟：整个生命周期用确定的 at 推进，不依赖 time.Now / sleep。
	at := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

	seq := 0
	add := func(b session.Block) session.Block {
		t.Helper()
		if b.Seq == 0 {
			seq++
			b.Seq = seq
		} else if b.Seq > seq {
			seq = b.Seq
		}
		if b.Pos == 0 {
			b.Pos = 1
		}
		if err := manager.AppendBlocks(ctx, key, []session.Block{b}); err != nil {
			t.Fatalf("append block seq=%d rev=%d: %v", b.Seq, b.Revision, err)
		}
		typ := agenttypes.EventTypeToolCall
		if b.Revision != 0 {
			typ = agenttypes.EventTypeToolUpdate
		}
		event := updateToEvent(agenttypes.Event{Type: typ, Data: *b.ToolCall})
		event.MindFSID = b.MindFSID
		hub.BroadcastSessionStream(root.ID, key, event)
		return b
	}
	running := func(callID, turnID, kind string) session.Block {
		return session.Block{
			Type: session.BlockTypeToolCall, MindFSID: turnID,
			ToolCall: &agenttypes.ToolCall{CallID: callID, Title: callID, Status: "running", Kind: agenttypes.ToolKind(kind)},
		}
	}
	completed := func(callID, turnID, kind string, rev int) session.Block {
		return session.Block{
			Revision: rev, Type: session.BlockTypeToolCall, MindFSID: turnID,
			ToolCall: &agenttypes.ToolCall{CallID: callID, Title: callID, Status: "complete", Kind: agenttypes.ToolKind(kind)},
		}
	}
	probe := func(when time.Time) (turnID, callID string, found bool) {
		t.Helper()
		got, ok, err := reader.ReadRunningToolCall(ctx, root.ID, key, when)
		if err != nil {
			t.Fatalf("ReadRunningToolCall: %v", err)
		}
		return got.TurnID, got.CallID, ok
	}

	// 1) 开始：当前活回合 turn-1 + 一个明确 running 的长工具 → 找到。
	t1 := hub.SetPendingReply(root.ID, key, "Probe", "turn-1")
	if t1 != "turn-1" {
		t.Fatalf("SetPendingReply turn = %q, want turn-1", t1)
	}
	add(running("reading", t1, string(agenttypes.ToolKindRead)))
	if _, _, found := probe(at); found {
		t.Fatal("read in flight is not long computation")
	}
	add(completed("reading", t1, string(agenttypes.ToolKindRead), 1))
	longRun := add(running("call-long", t1, string(agenttypes.ToolKindExecute)))
	if turn, call, found := probe(at); !found || turn != t1 || call != "call-long" {
		t.Fatalf("start: found=%v turn=%q call=%q, want found turn-1/call-long", found, turn, call)
	}

	// 2) 完成：同 (seq,pos) 更高 revision 的 complete 取代 running → 不再报在飞。
	at = at.Add(2 * time.Minute)
	longDone := completed("call-long", t1, string(agenttypes.ToolKindExecute), longRun.Revision+1)
	longDone.Seq = longRun.Seq
	longDone.Pos = longRun.Pos
	add(longDone)
	if _, _, found := probe(at); found {
		t.Fatalf("complete: 完成修订落盘后不应再报 running 工具")
	}

	// 3) 旧回合/换绑：上一轮遗留的 running 孤儿属于旧 turn；结束旧回合、开新回合
	//    turn-2 后，旧 MindFSID 的 running 不能在新回合续期。
	at = at.Add(time.Minute)
	add(running("call-orphan", t1, string(agenttypes.ToolKindExecute)))
	hub.ClearSessionPending(key, t1)
	t2 := hub.SetPendingReply(root.ID, key, "Probe", "turn-2")
	at = at.Add(time.Minute)
	if _, _, found := probe(at); found {
		t.Fatalf("old turn: 旧回合 %s 的 running 孤儿不得在当前回合 %s 豁免", t1, t2)
	}

	// 4) 连续读取：当前回合反复完成 read、hub 活跃（静默心跳/活跃位），假时钟推进
	//    越过停滞阈值，也不能产生或续期 running 豁免；历史孤儿同样不续期。
	for i := 0; i < 4; i++ {
		at = at.Add(5 * time.Minute)
		read := completed("call-read-"+string(rune('a'+i)), t2, string(agenttypes.ToolKindRead), 0)
		add(read)
		if _, _, found := probe(at); found {
			t.Fatalf("continuous read #%d: 已完成 read / 心跳不得续期 running 豁免", i)
		}
	}
	at = at.Add(20 * time.Minute)
	if _, _, found := probe(at); found {
		t.Fatalf("idle+reads: 仅时间流逝与读取/心跳不得续期 running 豁免")
	}

	// 5) 结束/重启失联：hub 内存活态丢失（新空 hub 等价 StreamHub 重启）→ 失败关闭，
	//    即使磁盘上仍有旧 running 块也不回退磁盘、不豁免。
	app.mu.Lock()
	app.streamHub = NewStreamHub()
	app.mu.Unlock()
	hub = app.GetSessionStreamHub()
	at = at.Add(time.Minute)
	if _, _, found := probe(at); found {
		t.Fatalf("restart/end: hub 无活回合时必须失败关闭，不得信任磁盘 stale running")
	}

	// 6) 恢复核查：重启后新回合 turn-3 活跃；旧孤儿仍是旧 turn，不被信任；只有新回合
	//    真实出现的 running 工具才恢复豁免。
	t3 := hub.SetPendingReply(root.ID, key, "Probe", "turn-3")
	at = at.Add(time.Minute)
	if _, _, found := probe(at); found {
		t.Fatalf("recovery: 重启后旧孤儿不得在新回合 %s 豁免", t3)
	}
	add(running("call-fresh", t3, string(agenttypes.ToolKindExecute)))
	if turn, call, found := probe(at); !found || turn != t3 || call != "call-fresh" {
		t.Fatalf("recovery: 新回合当前 running 工具应被找到, got found=%v turn=%q call=%q", found, turn, call)
	}

	// 同一用户消息续跑可以复用 turnID，旧执行的 running 不能延续。
	hub.ClearSessionPending(key, t3)
	hub.SetPendingReply(root.ID, key, "Probe", t3)
	if _, _, found := probe(at); found {
		t.Fatal("old execution survived resume")
	}
	var _ kanban.TaskWakeLiveToolReader = routerTranscriptReader{}
}
