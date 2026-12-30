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
	for _, name := range []string{"codex", "claude", "antigravity"} {
		t.Run(name, func(t *testing.T) { checkChatSteerWebSocketHistory(t, name, false) })
	}
}

func checkChatSteerWebSocketHistory(t *testing.T, name string, auto bool) {
	receipt, status := types.SteerReceiptSent, "sent"
	switch name {
	case "codex":
		receipt, status = types.SteerReceiptConfirmed, "confirmed"
	case "antigravity":
		status = "agy_sent"
	}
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
	chat, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: name})
	if err != nil {
		t.Fatal(err)
	}
	key := chat.Key
	mid := session.NewUserTurnMindFSID(key, 1)
	seq, err := m.AddExchangeForAgentAtWithIdentityFactory(ctx, chat, "user", "", name, "", "", "", time.Now(), func(n int) session.ExchangeIdentity { return session.ExchangeIdentity{MindFSID: mid, TurnSeq: n} })
	if err != nil || seq != 1 {
		t.Fatal(seq, err)
	}
	if err := m.AppendBlocks(ctx, key, []session.Block{{Seq: seq, Pos: 0, MindFSID: mid, Type: session.BlockTypeText, Text: "original"}}); err != nil {
		t.Fatal(err)
	}
	hub := app.GetSessionStreamHub()
	conn := dialHub(t, hub)
	user, _ := hub.SetPendingUserAt(root.ID, key, "", name, "", "", "", "", "", false, "original", time.Now(), seq)
	hub.allowChatSteer(key, mid, *user)
	calls := 0
	q := QueuedUserMessage{ID: "ticket", PendingUserMessage: *user, steer: &chatSteerTarget{root: root.ID, turn: mid, send: func(ctx context.Context, body string) (types.SteerReceipt, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok || body != "addition" {
			t.Fatal(body)
		}
		if name == "antigravity" {
			types.NotifySteerSubmitted(ctx)
		}
		return receipt, nil
	}}}
	q.Content = "addition"
	queue, _, claimed := hub.reserveOrQueueSessionMessageAuto(root.ID, key, "", q, auto)
	req := WSRequest{Payload: map[string]any{"root_id": root.ID, "session_key": key, "queue_id": q.ID, "steer_token": queue[0].SteerToken, "steer_mode": queue[0].SteerMode}}
	h := &WSHandler{AppContext: app}
	if auto {
		if claimed == nil || len(queue) != 1 || queue[0].SteerState != "sending" {
			t.Fatal(queue)
		}
		hub.BindSessionClient(key, "test-client")
		hub.BroadcastSessionQueueUpdated(root.ID, key, queue)
		h.deliverClaimedChatSteer(root.ID, key, *claimed)
	} else {
		h.handleSessionQueueSteer("test-client", req)
	}
	before := readBroadcast(t, conn, "session.queue.updated").Payload
	first := before["queue"].([]any)[0].(map[string]any)
	placement := first["steer_placement"].(map[string]any)
	if first["steer_state"] != "sending" || placement["mindfs_id"] != mid || placement["user_seq"] != float64(seq) || placement["timestamp"] == "" {
		t.Fatal(first)
	}
	if name == "antigravity" {
		pending := readBroadcast(t, conn, "session.queue.updated").Payload
		row := pending["queue"].([]any)[0].(map[string]any)
		if row["steer_placement"].(map[string]any)["timestamp"] != placement["timestamp"] || row["steer_state"] != "sent" || row["steer_mode"] != "agy_prompt" {
			t.Fatal(row)
		}
	}
	result := readBroadcast(t, conn, "session.queue.steer_result").Payload
	after := readBroadcast(t, conn, "session.queue.updated").Payload
	if result["steer_timestamp"] != placement["timestamp"] || before["queue_revision"].(float64) >= after["queue_revision"].(float64) || len(after["queue"].([]any)) != 0 || result["status"] != status || result["mindfs_id"] != mid || result["content"] != "addition" || result["user_seq"] != float64(1) {
		t.Fatal(before, result, after)
	}
	h.handleSessionQueueSteer("test-client", req)
	if readBroadcast(t, conn, "session.queue.steer_result").Payload["status"] != "stale" || calls != 1 {
		t.Fatal("duplicate delivery")
	}
	if s := hub.pendingSessions[key]; !s.Active || s.User.Content != "original" {
		t.Fatal("lost active turn")
	}
	blocks, err := m.GetBlocksWindow(ctx, key, map[int]bool{seq: true})
	if err != nil || len(blocks) != 2 || blocks[0].Text != "original" || blocks[1].Text != "addition" || blocks[1].SteerQueueID != q.ID || blocks[1].SteerStatus != status {
		t.Fatal(blocks, err)
	}
}

func TestChatSteerDefaultDeliveryPersistsHistory(t *testing.T) {
	for _, name := range []string{"codex", "claude", "antigravity"} {
		t.Run(name, func(t *testing.T) { checkChatSteerWebSocketHistory(t, name, true) })
	}
}

func TestAGYRejectedReceiptSettledBeforeTurnCanFinish(t *testing.T) {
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
	chat, err := m.Create(t.Context(), session.CreateInput{Type: session.TypeChat, Agent: "antigravity"})
	if err != nil {
		t.Fatal(err)
	}
	hub := app.GetSessionStreamHub()
	user, turn := hub.SetPendingUserAt(root.ID, chat.Key, "", "antigravity", "", "", "", "", "", false, "original", time.Now(), 1)
	hub.allowChatSteer(chat.Key, turn, *user)
	observed := make(chan []QueuedUserMessage, 1)
	q := QueuedUserMessage{ID: "followup", PendingUserMessage: *user, steer: &chatSteerTarget{root: root.ID, turn: turn}}
	q.steer.send = func(ctx context.Context, _ string) (types.SteerReceipt, error) {
		types.NotifySteerSubmitted(ctx)
		settled := types.SteerSettled(ctx)
		if settled == nil {
			t.Error("missing settlement handoff")
			return types.SteerReceiptRejected, nil
		}
		go func() {
			<-settled
			_, rows, _ := hub.queueSnapshot(chat.Key)
			hub.ClearSessionPending(chat.Key, turn)
			observed <- rows
		}()
		return types.SteerReceiptRejected, nil
	}
	_, _, claimed := hub.reserveOrQueueSessionMessageAuto(root.ID, chat.Key, "", q, true)
	if claimed == nil {
		t.Fatal("steer was not claimed")
	}
	(&WSHandler{AppContext: app}).deliverClaimedChatSteer(root.ID, chat.Key, *claimed)
	select {
	case rows := <-observed:
		if len(rows) != 1 || rows[0].ID != q.ID || rows[0].SteerState != "rejected" {
			t.Fatalf("queue at settlement: %+v", rows)
		}
	case <-time.After(time.Second):
		t.Fatal("settlement was not signaled")
	}
}
