package usecase

import (
	"context"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
	"strings"
	"testing"
	"time"
)

func TestHandoffIncludesSteerRestrictionsAndSentLabel(t *testing.T) {
	ctx := context.Background()
	m := session.NewManager(rootfs.NewRootInfo("root", "root", t.TempDir()))
	s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if err = m.AddExchangeForAgentAt(ctx, s, "user", "", "codex", "", "", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	blocks := []session.Block{{Seq: 1, Pos: 0, Type: session.BlockTypeText, Text: "original", Step: 0}, {Seq: 1, Pos: 1, Type: session.BlockTypeSteer, Text: "禁止重跑独特任务", Step: 0, SteerQueueID: "q", SteerStatus: "confirmed"}, {Seq: 1, Pos: 2, Type: session.BlockTypeSteer, Text: "不要重跑训练任务", Step: 0, SteerQueueID: "q2", SteerStatus: "sent"}}
	if err = m.AppendBlocks(ctx, s.Key, blocks); err != nil {
		t.Fatal(err)
	}
	packet := (&Service{}).buildHandoffPacket(ctx, handoffBuildInput{Manager: m, Session: s, Incremental: true, CursorSeq: 1})
	rendered := renderHandoffPacket(packet)
	if !strings.Contains(rendered, "constraint: seq=1 role=user provenance=history text=禁止重跑独特任务") || !strings.Contains(rendered, "[confirmed in-turn addition] 禁止重跑独特任务") || !strings.Contains(rendered, "[handed to Claude SDK; delivery unconfirmed] 不要重跑训练任务") {
		t.Fatal(rendered)
	}
	if !strings.Contains(rendered, "provenance=history delivery=handed_to_claude_sdk_unconfirmed text=不要重跑训练任务") {
		t.Fatal(rendered)
	}
}

func TestHandoffIncrementalDoesNotReplayEarlierSteer(t *testing.T) {
	blocks := []session.Block{{Seq: 1, Type: session.BlockTypeSteer, Text: "old", SteerQueueID: "old"}, {Seq: 2, Type: session.BlockTypeSteer, Text: "same", SteerQueueID: "same"}, {Seq: 3, Type: session.BlockTypeText, Text: "new"}}
	got := selectHandoffRecent(blocks, 2, true)
	if len(got) != 2 || got[0].Text != "same" || got[1].Text != "new" {
		t.Fatalf("recent: %+v", got)
	}
}
