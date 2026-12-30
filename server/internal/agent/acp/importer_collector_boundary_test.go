package acp

import (
	acpsdk "github.com/coder/acp-go-sdk"
	"testing"
)

func TestCollectorPreservesUnsupportedUserBoundary(t *testing.T) {
	c := &importCollector{}
	c.handle(agentChunk("old answer", ""))
	c.handle(SessionUpdate{Raw: acpsdk.SessionUpdate{UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{Content: acpsdk.ContentBlock{}}}})
	c.handle(agentChunk("new answer", ""))
	got := c.snapshot()
	if len(got) != 3 || got[1].Role != "user" || got[0].Content != "old answer" || got[2].Content != "new answer" {
		t.Fatalf("lost user boundary: %+v", got)
	}
}

func TestCollectorPreservesUserChunkWhitespace(t *testing.T) {
	c := &importCollector{}
	c.handle(userChunk("first", turnA))
	c.handle(userChunk("  ", turnA))
	c.handle(userChunk("second", turnA))
	got := c.snapshot()
	if len(got) != 1 || got[0].Content != "first  second" {
		t.Fatalf("user chunks: %+v", got)
	}
}

func TestCollectorPreservesEmptyUserBoundary(t *testing.T) {
	c := &importCollector{}
	c.handle(agentChunk("old", ""))
	c.handle(userChunk("", ""))
	c.handle(agentChunk("new", ""))
	got := c.snapshot()
	if len(got) != 3 || got[1].Role != "user" {
		t.Fatalf("missing empty user boundary: %+v", got)
	}
}
