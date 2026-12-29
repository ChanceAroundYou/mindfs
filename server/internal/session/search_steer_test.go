package session

import (
	"context"
	"testing"
	"time"
)

func TestSearchFindsSteerAfterPriorSearch(t *testing.T) {
	m, s := newSearchSession(t, "chat")
	seq := addRow(t, m, s, "user", "", "codex", time.Now())
	mustAppendBlocks(t, m, s.Key, []Block{{Seq: seq, Pos: 0, Type: BlockTypeText, Text: "original", Step: 0}})
	if hits, err := m.Search(context.Background(), SearchOptions{Query: "uniquefollowup"}); err != nil || len(hits) != 0 {
		t.Fatal(hits, err)
	}
	mustAppendBlocks(t, m, s.Key, []Block{{Seq: seq, Pos: 1, Type: BlockTypeSteer, Text: "uniquefollowup", Step: 0, SteerQueueID: "q"}})
	hits, err := m.Search(context.Background(), SearchOptions{Query: "uniquefollowup"})
	if err != nil || len(hits) != 1 || hits[0].Seq != seq || hits[0].MatchType != "user" {
		t.Fatal(hits, err)
	}
}
