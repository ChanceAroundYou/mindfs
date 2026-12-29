package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	"mindfs/server/internal/agent/types"
)

type routerFrame struct {
	ID     json.RawMessage
	Method string
	Result json.RawMessage
	Error  *struct{ Code int }
	Params json.RawMessage
}
type routerCall struct {
	ThreadID, TurnID, CallID, Namespace, Tool string
	Arguments                                 json.RawMessage
}
type routerAnswer struct {
	call   routerCall
	result map[string]any
}

type routerRPC struct {
	s                          *routerSession
	encoder                    *json.Encoder
	thread, turn               string
	calls                      map[string]routerAnswer
	usage                      *types.TokenUsage
	window                     types.ContextWindow
	imageBytes                 int
	structured                 bool
	sentText                   bool
	stats                      *types.ReviewOutput
	doneItems                  map[string]bool
	blankFinal                 string
	invalidFinal               bool
	messageEvents, deltaEvents int
}

func (r *routerRPC) request(id int, method string, params any) error {
	return r.encoder.Encode(map[string]any{"id": id, "method": method, "params": params})
}

func (r *routerRPC) startThread() error {
	if err := r.encoder.Encode(map[string]string{"method": "initialized"}); err != nil {
		return err
	}
	specs := make([]map[string]any, 0, len(r.s.tools))
	for _, t := range r.s.tools {
		specs = append(specs, map[string]any{"type": "function", "name": t.Name, "description": t.Description, "inputSchema": t.InputSchema, "deferLoading": false})
	}
	params := map[string]any{
		"model": r.s.model, "allowProviderModelFallback": false, "ephemeral": true, "environments": []string{},
		"approvalPolicy": "never", "sandbox": "read-only", "dynamicTools": specs,
		"baseInstructions":      "Follow the supplied MindFS role instructions. Use only the provided router functions.",
		"developerInstructions": r.s.instructions,
	}
	r.setServiceTier(params)
	return r.request(2, "thread/start", params)
}

// Match the ordinary Codex SDK. An explicit null clears an inherited tier.
func (r *routerRPC) setServiceTier(params map[string]any) {
	switch r.s.fastService {
	case "on":
		params["serviceTier"] = "fast"
	case "off":
		params["serviceTier"] = nil
	}
}

func (r *routerRPC) startTurn(ctx context.Context, raw json.RawMessage, content string) error {
	var open struct {
		Thread struct {
			ID           string
			Ephemeral    bool
			Environments []json.RawMessage
		}
		Model, ApprovalPolicy string
		Sandbox               struct {
			Type          string
			NetworkAccess *bool
		}
	}
	if json.Unmarshal(raw, &open) != nil || open.Thread.ID == "" || !open.Thread.Ephemeral || open.Thread.Environments == nil || len(open.Thread.Environments) != 0 ||
		open.Model != r.s.model || open.ApprovalPolicy != "never" || open.Sandbox.Type != "readOnly" || open.Sandbox.NetworkAccess == nil || *open.Sandbox.NetworkAccess {
		return errors.New("Codex did not confirm isolated router thread or requested model")
	}
	r.thread = open.Thread.ID
	params := map[string]any{"threadId": r.thread, "input": []any{map[string]string{"type": "text", "text": content}}, "environments": []string{}}
	r.setServiceTier(params)
	if r.s.effort != "" {
		params["effort"] = r.s.effort
	}
	if schema := types.RouterOutputSchemaFromContext(ctx); schema != nil {
		params["outputSchema"] = schema
		r.structured = true
		r.stats = types.ReviewOutputFromContext(ctx)
	}
	return r.request(3, "turn/start", params)
}

// One reader serializes callbacks with turn completion. A call belongs to exactly
// this thread and turn. A retransmission can replay the result, never the action.
func (r *routerRPC) reply(ctx context.Context, f routerFrame) error {
	var c routerCall
	if f.Method != "item/tool/call" || len(f.ID) == 0 || json.Unmarshal(f.Params, &c) != nil || c.ThreadID != r.thread || c.TurnID != r.turn || r.turn == "" || c.CallID == "" || c.Namespace != "" || len(c.Arguments) == 0 || c.Arguments[0] != '{' {
		return errors.New("unexpected Codex router callback")
	}
	if r.blankFinal != "" {
		r.invalidFinal = true
	}
	a, ok := r.calls[c.CallID]
	if ok {
		if a.call.Tool != c.Tool || !bytes.Equal(a.call.Arguments, c.Arguments) {
			return errors.New("conflicting Codex router call id")
		}
	} else {
		for _, t := range r.s.tools {
			if t.Name != c.Tool {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			text, err := t.Handler(ctx, c.Arguments)
			if err != nil {
				text = err.Error()
			}
			item := map[string]string{"type": "inputText", "text": text}
			if c.Tool == "router_view_image" && err == nil {
				if !strings.HasPrefix(text, "data:image/jpeg;base64,") || len(text) > (4<<20)+32 {
					return errors.New("invalid project image result")
				}
				// Leave space for text, tools and earlier responses under the provider request limit.
				if r.imageBytes+len(text) > 10<<20 {
					err = errors.New("IMAGE_TURN_LIMIT")
					item["text"] = err.Error()
				} else {
					r.imageBytes += len(text)
					item = map[string]string{"type": "inputImage", "imageUrl": text}
				}
			}
			a = routerAnswer{call: c, result: map[string]any{"success": err == nil, "contentItems": []any{item}}}
			r.calls[c.CallID] = a
			break
		}
		if a.result == nil {
			return errors.New("unregistered Codex router tool")
		}
	}
	return r.encoder.Encode(map[string]any{"id": f.ID, "result": a.result})
}

func (s *routerSession) exchange(ctx context.Context, src io.Reader, dst io.Writer, content string) error {
	r := routerRPC{s: s, encoder: json.NewEncoder(dst), calls: make(map[string]routerAnswer)}
	if err := r.request(1, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "mindfs-router", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}); err != nil {
		return err
	}
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 65536), 16<<20)
	expected := 1
	// A notification can race the response to turn/start. Hold it until the
	// response supplies the authoritative turn ID. Never defer tool callbacks.
	var early []routerFrame
	earlyBytes := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var f routerFrame
		if json.Unmarshal(scanner.Bytes(), &f) != nil {
			return errors.New("invalid Codex router frame")
		}
		switch {
		case f.Method != "" && len(f.ID) > 0:
			if err := r.reply(ctx, f); err != nil {
				return err
			}
		case f.Method != "":
			if expected == 3 {
				earlyBytes += len(scanner.Bytes())
				if len(early) >= 128 || earlyBytes > 1<<20 {
					return errors.New("too many Codex router notifications before turn confirmation")
				}
				early = append(early, f)
				continue
			}
			done, err := r.notification(f)
			if err != nil || done {
				return err
			}
		default:
			var id int
			if json.Unmarshal(f.ID, &id) != nil || id != expected || id > 3 {
				return errors.New("unexpected Codex router response")
			}
			if f.Error != nil {
				return fmt.Errorf("Codex router startup step %d failed (RPC %d)", id, f.Error.Code)
			}
			if len(f.Result) == 0 {
				return errors.New("missing Codex router result")
			}
			switch id {
			case 1:
				if err := r.startThread(); err != nil {
					return err
				}
			case 2:
				if err := r.startTurn(ctx, f.Result, content); err != nil {
					return err
				}
			case 3:
				var v struct{ Turn struct{ ID string } }
				if json.Unmarshal(f.Result, &v) != nil || v.Turn.ID == "" {
					return errors.New("Codex did not start router turn")
				}
				r.turn = v.Turn.ID
				for _, event := range early {
					done, err := r.notification(event)
					if err != nil || done {
						return err
					}
				}
				early = nil
			}
			expected++
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errors.New("Codex router stopped before turn completion")
}

func (r *routerRPC) notification(f routerFrame) (bool, error) {
	var p struct {
		ThreadID, TurnID string
		Turn             struct {
			ID, Status string
			Items      []json.RawMessage
		}
		Item       json.RawMessage
		Delta      string
		TokenUsage struct {
			Last               struct{ TotalTokens int }
			ModelContextWindow int
			Total              struct {
				InputTokens, OutputTokens int
				CachedInputTokens         *int
			}
		}
	}
	switch f.Method {
	case "turn/completed", "item/started", "item/completed", "thread/tokenUsage/updated",
		"item/reasoning/summaryTextDelta", "item/reasoning/textDelta", "item/agentMessage/delta":
	default:
		return false, nil
	}
	if json.Unmarshal(f.Params, &p) != nil || r.turn == "" || p.ThreadID != r.thread {
		return false, errors.New("unexpected Codex router event")
	}
	if f.Method == "turn/completed" {
		if p.Turn.ID != r.turn || p.Turn.Status != "completed" {
			return false, fmt.Errorf("Codex router turn not completed (status %q)", p.Turn.Status)
		}
		if !r.structured && !r.sentText {
			r.restoreTerminalItem(p.Turn.Items)
			if !r.sentText {
				log.Printf("[agent/codex] router.empty_final completed_messages=%d text_deltas=%d terminal_items=%d", r.messageEvents, r.deltaEvents, len(p.Turn.Items))
			}
		}
		r.s.emit(types.EventTypeMessageDone, types.MessageDone{TokenUsage: r.usage, ContextWindow: r.window})
		return true, nil
	}
	if p.TurnID != r.turn {
		return false, errors.New("stale Codex router event")
	}
	// Keep the idle watchdog informed without duplicating text or exposing private reasoning.
	if f.Method == "item/reasoning/summaryTextDelta" || f.Method == "item/reasoning/textDelta" || f.Method == "item/agentMessage/delta" {
		if p.Delta != "" {
			if f.Method == "item/agentMessage/delta" {
				r.deltaEvents++
			}
			phase := types.RouterThinking
			if f.Method == "item/agentMessage/delta" {
				phase = types.RouterGenerating
			}
			r.s.emit(types.EventTypeRouterActivity, phase)
		}
		return false, nil
	}
	if f.Method == "thread/tokenUsage/updated" {
		// The aggregate counts every tool step; only Last is the current window.
		if p.TokenUsage.Last.TotalTokens > 0 && p.TokenUsage.ModelContextWindow > 0 {
			r.window = types.ContextWindow{TotalTokens: p.TokenUsage.Last.TotalTokens, ModelContextWindow: p.TokenUsage.ModelContextWindow}
		}
		total := p.TokenUsage.Total
		r.usage = &types.TokenUsage{InputTokens: total.InputTokens, OutputTokens: total.OutputTokens, CacheReadTokens: total.CachedInputTokens}
		return false, nil
	}
	var item struct{ ID, Type, Text, Phase string }
	if err := json.Unmarshal(p.Item, &item); err != nil {
		return false, err
	}
	started := f.Method == "item/started"
	switch item.Type {
	case "agentMessage":
		if !started {
			r.messageEvents++
			if !r.structured && item.Phase != "commentary" && strings.TrimSpace(item.Text) == "" {
				if item.Phase != "final_answer" || item.ID == "" || r.doneItems[item.ID] || r.blankFinal != "" {
					r.invalidFinal = true
				}
				r.blankFinal = item.ID
				return false, nil
			}
			if r.doneItems == nil {
				r.doneItems = make(map[string]bool)
			}
			if item.ID != "" {
				r.doneItems[item.ID] = true
			}
		}
		if !started && r.stats != nil {
			if item.Phase == "commentary" {
				r.stats.Commentary.Add(1)
			} else {
				r.stats.RPC.Add(len(item.Text))
			}
		}
		if !started && item.Phase != "commentary" {
			// MessageText otherwise concatenates separate replies across tool steps.
			if r.structured && r.sentText {
				return false, errors.New("multiple Codex router final messages")
			}
			r.sentText = true
			r.s.emit(types.EventTypeMessageChunk, types.MessageChunk{Content: item.Text})
		}
	case "dynamicToolCall":
		if r.blankFinal != "" {
			r.invalidFinal = true
		}
		if tool, ok := mapDynamicToolCall(p.Item, started); ok {
			tool.Meta["input"] = tool.Meta["arguments"]
			event := types.EventTypeToolUpdate
			if started {
				event = types.EventTypeToolCall
			}
			r.s.emit(event, tool)
		}
	case "contextCompaction":
		// Native compaction is a boundary inside this turn. The summary
		// belongs to the model, never to the user-facing final answer.
		if !started {
			r.window = types.ContextWindow{}
			r.s.emit(types.EventTypeCompact, types.CompactNotice{ID: item.ID, Status: "complete"})
		}
	case "userMessage", "reasoning":
	default:
		return false, fmt.Errorf("unexpected Codex router item %q", item.Type)
	}
	return false, nil
}

// The turn snapshot is authoritative only for this confirmed turn. Require one
// explicitly final message after all tool calls and never replay a completed item.
func (r *routerRPC) restoreTerminalItem(items []json.RawMessage) {
	var final string
	var found bool
	for _, raw := range items {
		var item struct{ ID, Type, Text, Phase string }
		if json.Unmarshal(raw, &item) != nil {
			return
		}
		switch item.Type {
		case "agentMessage":
			if item.Phase == "commentary" {
				continue
			}
			if found || item.Phase != "final_answer" || item.ID == "" || r.doneItems[item.ID] || r.invalidFinal || (r.blankFinal != "" && item.ID != r.blankFinal) || strings.TrimSpace(item.Text) == "" {
				return
			}
			final, found = item.Text, true
		case "dynamicToolCall", "contextCompaction":
			if found {
				return
			}
		case "userMessage", "reasoning":
		default:
			return
		}
	}
	if found {
		r.sentText = true
		r.s.emit(types.EventTypeMessageChunk, types.MessageChunk{Content: final})
	}
}
