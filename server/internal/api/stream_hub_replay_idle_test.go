package api

import (
	"testing"
	"time"
)

// 2026-12-10：空闲会话上的 WS 重连不再发「只有 reset、没有内容」的首帧。
//
// 症状：页面反复闪烁。每次断线重连都挂到当前会话上，ReplayPending 无条件先发
// 一帧 `session.stream{reset:true}`；客户端收到 reset 就丢掉瞬时尾巴再重建，
// 即使这一轮根本没有在途回合、没有任何待重放事件 —— 纯属白闪。
func TestReplayPendingIdleSessionSendsNoResetFrame(t *testing.T) {
	hub := NewStreamHub()
	conn := dialHub(t, hub)
	hub.BindSessionClient("sess-idle", "test-client")

	hub.ReplayPending("root-1", "test-client", "sess-idle")

	// 空闲会话只会有队列快照这一帧（rootID 已知），但不允许出现 session.stream。
	deadline := time.Now().Add(400 * time.Millisecond)
	for {
		_ = conn.SetReadDeadline(deadline)
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			return // 读超时 = 没有更多帧，符合预期
		}
		if resp.Type == "session.stream" {
			t.Fatalf("idle replay must not send a reset frame, got %#v", resp.Payload)
		}
	}
}

// 对照：真有在途事件时必须照常发带 reset 的首帧，否则客户端看不到当前回合内容。
func TestReplayPendingActiveSessionSendsResetFrame(t *testing.T) {
	hub := NewStreamHub()
	conn := dialHub(t, hub)
	hub.BindSessionClient("sess-active", "test-client")
	// 有在途回合（Active=true）才有「挂载快照」可重放。
	hub.SetPendingUserAt("root-1", "sess-active", "title", "codex", "", "", "", "", "", false, "prompt", time.Now(), 8)
	hub.AppendStreamEvent("root-1", "sess-active", StreamEvent{
		Type: "message_chunk",
		Data: map[string]any{"text": "hello"},
	})

	hub.ReplayPending("root-1", "test-client", "sess-active")

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		var resp WSResponse
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("expected a reset frame, read failed: %v", err)
		}
		if resp.Type != "session.stream" {
			continue
		}
		payload := resp.Payload
		if payload == nil {
			t.Fatalf("unexpected empty payload")
		}
		if payload["reset"] != true {
			t.Fatalf("first stream frame must carry reset=true, got %#v", payload)
		}
		return
	}
}
