package acp

import (
	"testing"

	"mindfs/server/internal/agent/types"
)

func TestKeepRepeatedACPIncrementWithSameMessageID(t *testing.T) {
	var text string
	for range 2 {
		u := newMessageChunkUpdate("s", "哈", nil)
		u.Raw.AgentMessageChunk.MessageId = msgID(turnA)
		v := convertEvent(u, nil).Data.(types.MessageChunk)
		if v.MessageID != turnA {
			t.Fatalf("lost id %q", v.MessageID)
		}
		text += v.Content
	}
	if text != "哈哈" {
		t.Fatalf("lost legitimate repetition %q", text)
	}
}
