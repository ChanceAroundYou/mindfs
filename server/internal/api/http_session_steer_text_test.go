package api

import (
	"mindfs/server/internal/session"
	"testing"
)

func TestExchangeTextIncludesIndependentSteer(t *testing.T) {
	blocks := []session.Block{{Type: session.BlockTypeText, Text: "original"}, {Type: session.BlockTypeSteer, Text: "limit", SteerQueueID: "q", SteerStatus: "confirmed"}, {Type: session.BlockTypeSteer, Text: "claude", SteerQueueID: "q2", SteerStatus: "sent"}}
	got := exchangeText(session.Exchange{}, blocks)
	want := "original\n\n[in-turn addition] limit\n\n[handed to Claude SDK; delivery unconfirmed] claude"
	if got != want {
		t.Fatalf("got %q", got)
	}
}
