package claude

import (
	"fmt"
	"strings"
	"testing"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
	types "mindfs/server/internal/agent/types"
)

func TestClaudeWireStreamMessageBoundaries(t *testing.T) {
	var text = map[string]*strings.Builder{}
	var thought strings.Builder
	s := &session{onUpdate: func(e types.Event) {
		switch v := e.Data.(type) {
		case types.MessageChunk:
			if text[v.ParentToolUseID] == nil {
				text[v.ParentToolUseID] = &strings.Builder{}
			}
			text[v.ParentToolUseID].WriteString(v.Content)
		case types.ThoughtChunk:
			thought.WriteString(v.Content)
		}
	}}
	send := func(raw string) {
		t.Helper()
		m, err := claudeagent.ParseMessage([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.dispatchMessage(m)
	}
	partial := func(parent, id, event string) {
		send(fmt.Sprintf(`{"type":"stream_event","uuid":%q,"parent_tool_use_id":%s,"event":%s}`, id, parent, event))
	}
	final := func(parent, id, content string) {
		send(fmt.Sprintf(`{"type":"assistant","uuid":%q,"parent_tool_use_id":%s,"message":{"role":"assistant","content":%s}}`, id, parent, content))
	}
	for _, p := range []string{`"a"`, `"b"`} {
		partial(p, "start", `{"type":"message_start"}`)
	}
	partial(`"a"`, "delta-a", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"A"}}`)
	partial(`"b"`, "delta-b", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"B"}}`)
	partial(`"a"`, "think", `{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"think"}}`)
	final(`"a"`, "final-a", `[{"type":"text","text":"A"},{"type":"thinking","text":"think"}]`)
	final(`"a"`, "final-a", `[{"type":"text","text":"A"}]`)
	final(`"b"`, "final-b", `[{"type":"text","text":"B"}]`)
	final(`"a"`, "new-a", `[{"type":"text","text":"A"}]`)
	partial(`null`, "start-main", `{"type":"message_start"}`)
	partial(`null`, "delta-main", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"main"}}`)
	final(`null`, "main-1", `[{"type":"text","text":"main"}]`)
	final(`null`, "main-2", `[{"type":"text","text":"next"}]`)
	if text["a"].String() != "AA" || text["b"].String() != "B" || text[""].String() != "mainnext" || thought.String() != "think" {
		t.Fatalf("text=%v a=%q b=%q main=%q thought=%q", text, text["a"], text["b"], text[""], thought.String())
	}
}

func TestClaudeStreamCompletesShortBlockAndLegacyDelta(t *testing.T) {
	var text strings.Builder
	s := &session{onUpdate: func(event types.Event) {
		if chunk, ok := event.Data.(types.MessageChunk); ok {
			text.WriteString(chunk.Content)
		}
	}}
	send := func(raw string) {
		t.Helper()
		msg, err := claudeagent.ParseMessage([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.dispatchMessage(msg)
	}
	send(`{"type":"stream_event","uuid":"start","parent_tool_use_id":null,"event":{"type":"message_start"}}`)
	send(`{"type":"stream_event","uuid":"delta","parent_tool_use_id":null,"event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"abc"}}}`)
	send(`{"type":"assistant","uuid":"f1","message":{"content":[{"type":"text","text":"abcdef"}]}}`)
	send(`{"type":"stream_event","event":"delta","delta":"hello"}`)
	send(`{"type":"assistant","uuid":"f2","message":{"content":[{"type":"text","text":"hello"}]}}`)
	if text.String() != "abcdefhello" {
		t.Fatalf("text=%q", text.String())
	}
}

func TestClaudeFinalUUIDScopeEndsAtTurnBoundary(t *testing.T) {
	var content strings.Builder
	s := &session{onUpdate: func(event types.Event) {
		if chunk, ok := event.Data.(types.MessageChunk); ok {
			content.WriteString(chunk.Content)
		}
	}}
	final := `{"type":"assistant","uuid":"same","message":{"content":[{"type":"text","text":"a"}]}}`
	send := func(raw string) {
		t.Helper()
		msg, err := claudeagent.ParseMessage([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.dispatchMessage(msg)
	}
	send(final)
	send(final)
	send(`{"type":"result","subtype":"success"}`)
	send(final)
	if content.String() != "aa" {
		t.Fatalf("content=%q", content.String())
	}
}

func TestClaudeSplitFinalBlocksAndTextCorrection(t *testing.T) {
	var body types.MessageText
	var thought strings.Builder
	var corrections []types.MessageCorrection
	s := &session{onUpdate: func(e types.Event) {
		switch v := e.Data.(type) {
		case types.MessageChunk:
			body.Append(v)
		case types.ThoughtChunk:
			thought.WriteString(v.Content)
		case types.MessageCorrection:
			corrections = append(corrections, v)
			if _, ok := body.Correct(v); !ok {
				t.Errorf("cannot apply correction %#v", v)
			}
		}
	}}
	send := func(raw string) {
		t.Helper()
		m, err := claudeagent.ParseMessage([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.dispatchMessage(m)
	}
	send(`{"type":"stream_event","uuid":"start","parent_tool_use_id":null,"event":{"type":"message_start"}}`)
	send(`{"type":"stream_event","uuid":"t","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think"}}}`)
	send(`{"type":"stream_event","uuid":"a","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"AB"}}}`)
	send(`{"type":"stream_event","uuid":"b","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"DE"}}}`)
	send(`{"type":"assistant","uuid":"f1","message":{"content":[{"type":"thinking","text":"think"}]}}`)
	send(`{"type":"assistant","uuid":"f2","message":{"content":[{"type":"text","text":"ABCDE"}]}}`)
	send(`{"type":"assistant","uuid":"f3","message":{"content":[{"type":"text","text":"next"}]}}`)
	if got := body.String(); got != "ABCDEnext" || thought.String() != "think" || len(corrections) != 1 {
		t.Fatalf("body=%q thought=%q corrections=%+v", got, thought.String(), corrections)
	}
	if corrections[0].Previous != "ABDE" || corrections[0].Content != "ABCDE" || corrections[0].ItemID == "" {
		t.Fatalf("correction=%+v", corrections[0])
	}
}

func TestClaudeChildCorrectionCarriesParent(t *testing.T) {
	var correction types.MessageCorrection
	s := &session{onUpdate: func(e types.Event) {
		if c, ok := e.Data.(types.MessageCorrection); ok {
			correction = c
		}
	}}
	send := func(raw string) {
		t.Helper()
		m, err := claudeagent.ParseMessage([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.dispatchMessage(m)
	}
	send(`{"type":"stream_event","uuid":"delta","parent_tool_use_id":"child","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"AC"}}}`)
	send(`{"type":"assistant","uuid":"final","parent_tool_use_id":"child","message":{"content":[{"type":"text","text":"ABC"}]}}`)
	if correction.ParentToolUseID != "child" || correction.Previous != "AC" || correction.Content != "ABC" || correction.ItemID == "" {
		t.Fatalf("correction=%+v", correction)
	}
}
