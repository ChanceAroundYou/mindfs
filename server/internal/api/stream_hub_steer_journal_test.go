package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestQueueResponseMergesJournalAsReadOnlyWithoutDuplicates(t *testing.T) {
	h, q := steerFixture(t)
	h.loadSteerNotices = func(root, key string) ([]session.ChatSteerJournalRecord, error) {
		return []session.ChatSteerJournalRecord{{QueueID: q.ID, Content: q.Content, State: "unknown"}, {QueueID: "old", Content: "possibly sent", State: "record_failed"}}, nil
	}
	resp := h.queueResponse("r", "k")
	rows, ok := resp.Payload["queue"].([]QueuedUserMessage)
	if !ok {
		t.Fatalf("queue type: %#v", resp.Payload["queue"])
	}
	if len(rows) != 2 || rows[0].ID != q.ID || rows[1].ID != "old" || rows[1].SteerState != "record_failed" || rows[1].SteerToken != "" || rows[1].steer != nil {
		t.Fatalf("queue: %+v", rows)
	}
	if got := h.pendingSessions["k"].Queue; len(got) != 1 {
		t.Fatalf("notice entered executable queue: %+v", got)
	}
}

func TestQueueRecoveryDoesNotHoldHubLockDuringIO(t *testing.T) {
	h := NewStreamHub()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h.loadSteerNotices = func(root, key string) ([]session.ChatSteerJournalRecord, error) {
		close(started)
		<-release
		return nil, nil
	}
	go func() { h.queueResponse("r", "k"); close(done) }()
	<-started
	locked := make(chan struct{})
	go func() { h.mu.Lock(); h.mu.Unlock(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("storage read held hub lock")
	}
	close(release)
	<-done
}

func TestRecoveredSteerCanBeRemovedAndInflightCannot(t *testing.T) {
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat})
	if err != nil {
		t.Fatal(err)
	}
	record := session.ChatSteerJournalRecord{SessionKey: chat.Key, QueueID: "old", Content: "maybe sent", UserSeq: 1, MindFSID: "turn"}
	if err = manager.BeginChatSteer(record); err != nil {
		t.Fatal(err)
	}
	h := &WSHandler{AppContext: app}
	hub := app.GetSessionStreamHub()
	if got := hub.queueResponse(root.ID, chat.Key).Payload["queue"].([]QueuedUserMessage); len(got) != 1 || got[0].SteerState != "unknown" {
		t.Fatalf("recovered: %+v", got)
	}
	if _, err = h.removeQueuedWithJournal(root.ID, chat.Key, "old"); err != nil {
		t.Fatal(err)
	}
	if got := hub.queueResponse(root.ID, chat.Key).Payload["queue"].([]QueuedUserMessage); len(got) != 0 {
		t.Fatalf("not removed: %+v", got)
	}
	record.QueueID = "active"
	if err = manager.BeginChatSteer(record); err != nil {
		t.Fatal(err)
	}
	user, turn := hub.SetPendingUserAt(root.ID, chat.Key, "", "antigravity", "m", "", "", "high", "", false, "original", time.Now(), 1)
	hub.allowChatSteer(chat.Key, turn, *user)
	q := QueuedUserMessage{ID: "active", PendingUserMessage: *user, steer: &chatSteerTarget{root: root.ID, turn: turn}}
	_, _, claimed := hub.reserveOrQueueSessionMessageAuto(root.ID, chat.Key, "", q, true)
	if claimed == nil || !hub.markAGYSubmitted(root.ID, chat.Key, *claimed) {
		t.Fatal("handoff failed")
	}
	if _, err = h.removeQueuedWithJournal(root.ID, chat.Key, "active"); err != nil {
		t.Fatal(err)
	}
	rows, err := manager.ListChatSteerNotices(chat.Key)
	if err != nil || len(rows) != 1 || rows[0].QueueID != "active" {
		t.Fatalf("inflight journal lost: %+v, %v", rows, err)
	}
}
