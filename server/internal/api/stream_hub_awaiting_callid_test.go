package api

import "testing"

// 本文件钉住 StreamHub.awaiting 的 call ID 关联（需求 3）：
// 错 ID 的收口不能误清一条正在等的提问；已收口的 call 不能被迟到的 created 复活。

func TestAwaitingWrongCallCloseKeepsLiveQuestion(t *testing.T) {
	hub := NewStreamHub()
	hub.SetPendingReply("root", "s1", "title")
	hub.MarkSessionAwaiting("root", "s1", "call-live", true)

	// 一条别的提问的终态/错 ID 收口：不得清掉正等回答的这条。
	hub.MarkSessionAwaiting("root", "s1", "call-stale", false)
	if !hub.AwaitingAnswer("s1") {
		t.Fatal("错 ID 的收口误清了正在等待的提问")
	}

	if hub.isClosedAskCallLocked("s1", "call-live") {
		t.Fatal("上一问的回执把新问题登记为已关闭")
	}

	// 正确的 call 收口才清位。
	hub.MarkSessionAwaiting("root", "s1", "call-live", false)
	if hub.AwaitingAnswer("s1") {
		t.Fatal("正确的 call 收口未清位")
	}
}

func TestAwaitingClosedCallCannotRevive(t *testing.T) {
	hub := NewStreamHub()
	hub.SetPendingReply("root", "s1", "title")
	hub.MarkSessionAwaiting("root", "s1", "call-1", true)
	hub.MarkSessionAwaiting("root", "s1", "call-1", false) // 工具终态/答完收口
	if hub.AwaitingAnswer("s1") {
		t.Fatal("收口后 awaiting 未清")
	}

	// 迟到/重复的 created 事件不得把已收口的历史提问重新点亮。
	hub.MarkSessionAwaiting("root", "s1", "call-1", true)
	if hub.AwaitingAnswer("s1") {
		t.Fatal("已收口的 call 被迟到事件复活")
	}

	// 新的 call ID 仍可正常点亮（保护是按 ID 的，不是全局锁）。
	hub.MarkSessionAwaiting("root", "s1", "call-2", true)
	if !hub.AwaitingAnswer("s1") {
		t.Fatal("新 call 应能点亮 awaiting")
	}
}

func TestAwaitingEmptyCallCloseStillClears(t *testing.T) {
	hub := NewStreamHub()
	hub.SetPendingReply("root", "s1", "title")
	hub.MarkSessionAwaiting("root", "s1", "call-1", true)

	// 不带 call ID 的收口（旧调用点）仍按原行为清位。
	hub.MarkSessionAwaiting("root", "s1", "", false)
	if hub.AwaitingAnswer("s1") {
		t.Fatal("无 ID 收口不应保留 awaiting")
	}
}
