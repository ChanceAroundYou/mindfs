package session

import (
	"context"
	"testing"
)

func TestChatSteerJournalRecoveryAndHistoryReconciliation(t *testing.T) {
	m := newBlockTestManager(t)
	key := newBlockTestSession(t, m)
	const turn = "11111111-2222-3333-4444-555555555555"
	writeExchangeLog(t, m, key, []Exchange{{Seq: 1, Role: "user", MindFSID: turn}})
	if err := m.AppendBlocks(context.Background(), key, []Block{{Seq: 1, Pos: 0, Type: BlockTypeText, Text: "original", MindFSID: turn}}); err != nil {
		t.Fatal(err)
	}
	record := ChatSteerJournalRecord{SessionKey: key, QueueID: "q", Content: "follow-up", UserSeq: 1, MindFSID: turn}
	if err := m.BeginChatSteer(record); err != nil {
		t.Fatal(err)
	}
	if err := m.BeginChatSteer(record); err == nil {
		t.Fatal("duplicate begin accepted")
	}
	if err := m.Shutdown(); err != nil {
		t.Fatal(err)
	}
	reopened := NewManager(m.root)
	defer reopened.Shutdown()
	rows, err := reopened.ListChatSteerNotices(key)
	if err != nil || len(rows) != 1 || rows[0].State != "unknown" {
		t.Fatalf("recovery: %+v, %v", rows, err)
	}
	if err := reopened.AppendChatSteer(key, 1, turn, "q", "follow-up"); err != nil {
		t.Fatal(err)
	}
	rows, err = reopened.ListChatSteerNotices(key)
	if err != nil || len(rows) != 0 {
		t.Fatalf("history reconciliation: %+v, %v", rows, err)
	}
}

func TestChatSteerJournalSessionIsolationAndDeletion(t *testing.T) {
	m := newBlockTestManager(t)
	key := newBlockTestSession(t, m)
	other := newBlockTestSession(t, m)
	record := ChatSteerJournalRecord{SessionKey: key, QueueID: "q", Content: "follow-up", UserSeq: 1, MindFSID: "turn"}
	if err := m.BeginChatSteer(record); err != nil {
		t.Fatal(err)
	}
	if err := m.SetChatSteerOutcome(key, "q", "record_failed"); err != nil {
		t.Fatal(err)
	}
	rows, err := m.ListChatSteerNotices(other)
	if err != nil || len(rows) != 0 {
		t.Fatalf("other session: %+v, %v", rows, err)
	}
	if err = m.Shutdown(); err != nil {
		t.Fatal(err)
	}
	m = NewManager(m.root)
	defer m.Shutdown()
	rows, err = m.ListChatSteerNotices(key)
	if err != nil || len(rows) != 1 || rows[0].State != "record_failed" {
		t.Fatalf("stored outcome: %+v, %v", rows, err)
	}
	if err := m.Delete(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	record.SessionKey = "missing"
	if err := m.BeginChatSteer(record); err == nil {
		t.Fatal("missing session accepted")
	}
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM session_chat_steers WHERE session_key = ?`, key).Scan(&n); err != nil || n != 0 {
		t.Fatalf("deleted session records: %d, %v", n, err)
	}
}
