package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestChatSteerWebSocketHistory(t *testing.T) {
	ctx := context.Background()
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	dir := t.TempDir()
	root, err := registry.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry}
	t.Cleanup(func() { _, _ = app.RemoveRoot(dir) })
	m, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	key := chat.Key
	mid := session.NewUserTurnMindFSID(key, 1)
	seq, err := m.AddExchangeForAgentAtWithIdentityFactory(ctx, chat, "user", "", "codex", "", "", "", time.Now(), func(n int) session.ExchangeIdentity { return session.ExchangeIdentity{MindFSID: mid, TurnSeq: n} })
	if err != nil || seq != 1 {
		t.Fatal(seq, err)
	}
	if err := m.AppendBlocks(ctx, key, []session.Block{{Seq: seq, Pos: 0, MindFSID: mid, Type: session.BlockTypeText, Text: "original"}}); err != nil {
		t.Fatal(err)
	}
	hub := app.GetSessionStreamHub()
	conn := dialHub(t, hub)
	user, _ := hub.SetPendingUserAt(root.ID, key, "", "codex", "", "", "", "", "", false, "original", time.Now(), seq)
	hub.allowChatSteer(key, mid, *user)
	calls := 0
	q := QueuedUserMessage{ID: "ticket", PendingUserMessage: *user, steer: &chatSteerTarget{root: root.ID, turn: mid, send: func(ctx context.Context, body string) (types.SteerReceipt, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok || body != "addition" {
			t.Fatal(body)
		}
		return types.SteerReceiptConfirmed, nil
	}}}
	q.Content = "addition"
	queue, _ := hub.reserveOrQueueSessionMessage(root.ID, key, "", q)
	req := WSRequest{Payload: map[string]any{"root_id": root.ID, "session_key": key, "queue_id": q.ID, "steer_token": queue[0].SteerToken}}
	h := &WSHandler{AppContext: app}
	h.handleSessionQueueSteer("test-client", req)
	before := readBroadcast(t, conn, "session.queue.updated").Payload
	result := readBroadcast(t, conn, "session.queue.steer_result").Payload
	after := readBroadcast(t, conn, "session.queue.updated").Payload
	if before["queue_revision"].(float64) >= after["queue_revision"].(float64) || len(after["queue"].([]any)) != 0 || result["status"] != "confirmed" || result["mindfs_id"] != mid || result["content"] != "addition" || result["user_seq"] != float64(1) {
		t.Fatal(before, result, after)
	}
	h.handleSessionQueueSteer("test-client", req)
	if readBroadcast(t, conn, "session.queue.steer_result").Payload["status"] != "stale" || calls != 1 {
		t.Fatal("duplicate delivery")
	}
	if s := hub.pendingSessions[key]; !s.Active || s.User.Content != "original\n\naddition" {
		t.Fatal("lost active turn")
	}
	blocks, err := m.GetBlocksWindow(ctx, key, map[int]bool{seq: true})
	if err != nil || len(blocks) != 2 || blocks[0].Text != "original" || blocks[1].Text != "\n\naddition" || blocks[1].SteerQueueID != q.ID {
		t.Fatal(blocks, err)
	}
}

func TestChatSteerDefaultDeliveryPersistsHistory(t *testing.T) {
	ctx := context.Background()
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	dir := t.TempDir()
	root, err := registry.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry}
	t.Cleanup(func() { _, _ = app.RemoveRoot(dir) })
	m, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	key := chat.Key
	mid := session.NewUserTurnMindFSID(key, 1)
	seq, err := m.AddExchangeForAgentAtWithIdentityFactory(ctx, chat, "user", "", "codex", "", "", "", time.Now(), func(n int) session.ExchangeIdentity { return session.ExchangeIdentity{MindFSID: mid, TurnSeq: n} })
	if err != nil || seq != 1 {
		t.Fatal(seq, err)
	}
	if err := m.AppendBlocks(ctx, key, []session.Block{{Seq: seq, Pos: 0, MindFSID: mid, Type: session.BlockTypeText, Text: "original"}}); err != nil {
		t.Fatal(err)
	}
	hub := app.GetSessionStreamHub()
	conn := dialHub(t, hub)
	user, _ := hub.SetPendingUserAt(root.ID, key, "", "codex", "", "", "", "", "", false, "original", time.Now(), seq)
	hub.allowChatSteer(key, mid, *user)
	calls := 0
	q := QueuedUserMessage{ID: "ticket", PendingUserMessage: *user, steer: &chatSteerTarget{root: root.ID, turn: mid, send: func(ctx context.Context, body string) (types.SteerReceipt, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok || body != "addition" {
			t.Fatal(body)
		}
		return types.SteerReceiptConfirmed, nil
	}}}
	q.Content = "addition"
	queue, queued, claimed := hub.reserveOrQueueSessionMessageAuto(root.ID, key, "", q, true)
	if !queued || claimed == nil || len(queue) != 1 || queue[0].SteerState != "sending" {
		t.Fatal(queue)
	}
	h := &WSHandler{AppContext: app}
	hub.BindSessionClient(key, "test-client")
	hub.BroadcastSessionQueueUpdated(root.ID, key, queue)
	h.deliverClaimedChatSteer(root.ID, key, *claimed)
	before := readBroadcast(t, conn, "session.queue.updated").Payload
	result := readBroadcast(t, conn, "session.queue.steer_result").Payload
	after := readBroadcast(t, conn, "session.queue.updated").Payload
	if before["queue_revision"].(float64) >= after["queue_revision"].(float64) || len(after["queue"].([]any)) != 0 || result["status"] != "confirmed" || result["mindfs_id"] != mid || result["content"] != "addition" || result["user_seq"] != float64(1) {
		t.Fatal(before, result, after)
	}
	if calls != 1 {
		t.Fatal("duplicate delivery")
	}
	if s := hub.pendingSessions[key]; !s.Active || s.User.Content != "original\n\naddition" {
		t.Fatal("lost active turn")
	}
	blocks, err := m.GetBlocksWindow(ctx, key, map[int]bool{seq: true})
	if err != nil || len(blocks) != 2 || blocks[0].Text != "original" || blocks[1].Text != "\n\naddition" || blocks[1].SteerQueueID != q.ID {
		t.Fatal(blocks, err)
	}
}
