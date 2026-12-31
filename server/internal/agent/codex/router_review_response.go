package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"mindfs/server/internal/agent/types"
)

// Codex 0.177.4 emits agentMessage for output_item.done but not for a
// message carried only in response.completed.output. Track one Responses
// request at a time. Never reconstruct a reply from fragments or tool output.
type reviewResponse struct {
	stats         *types.ReviewOutput
	done          *reviewMessage
	partial, tool bool
}

type reviewMessage struct {
	id, text string
}

func reviewOutput(item map[string]any) (*reviewMessage, error) {
	if item["type"] != "message" || item["phase"] == "commentary" {
		return nil, nil
	}
	parts, _ := item["content"].([]any)
	id, _ := item["id"].(string)
	if item["role"] != "assistant" || (item["phase"] != nil && item["phase"] != "final_answer") ||
		(item["status"] != nil && item["status"] != "completed") || len(parts) != 1 {
		return nil, errors.New("invalid Codex review message")
	}
	part, _ := parts[0].(map[string]any)
	text, ok := part["text"].(string)
	if !ok || part["type"] != "output_text" {
		return nil, errors.New("invalid Codex review content")
	}
	return &reviewMessage{id, text}, nil
}

// observe runs after the wire filter has verified the entire event, including
// every output item. The final text is opaque here; mindfs validates it once.
func (r *reviewResponse) observe(w io.Writer, event map[string]any) error {
	switch event["type"] {
	case "response.output_item.added", "response.output_item.done":
		item, _ := event["item"].(map[string]any)
		switch item["type"] {
		case "function_call":
			r.tool = true
		case "message":
			if event["type"] == "response.output_item.added" || item["phase"] == "commentary" {
				r.partial = true
				return nil
			}
			msg, err := reviewOutput(item)
			if err != nil || msg == nil {
				return err
			}
			if r.stats != nil {
				r.stats.Done.Add(len(msg.text))
			}
			if r.done != nil {
				return errors.New("multiple Codex review messages")
			}
			r.done = msg
		}
	case "response.output_text.delta", "response.output_text.done", "response.content_part.added", "response.content_part.done", "response.refusal.delta", "response.refusal.done":
		r.partial = true
		if r.stats != nil && event["type"] == "response.output_text.delta" {
			delta, _ := event["delta"].(string)
			r.stats.Deltas.Add(len(delta))
		}
	case "response.completed":
		if r.stats != nil {
			r.stats.Completed.Add(1)
		}
		response, _ := event["response"].(map[string]any)
		outputs, _ := response["output"].([]any)
		var final *reviewMessage
		for _, raw := range outputs {
			item, _ := raw.(map[string]any)
			if item["type"] == "function_call" {
				r.tool = true
			}
			msg, err := reviewOutput(item)
			if err != nil {
				return err
			}
			if msg == nil {
				continue
			}
			if r.stats != nil {
				r.stats.Terminal.Add(len(msg.text))
			}
			if final != nil {
				return errors.New("multiple Codex review messages")
			}
			final = msg
		}
		if final == nil {
			return nil
		}
		if r.done != nil {
			if *r.done != *final {
				return errors.New("conflicting Codex review messages")
			}
			return nil
		}
		if r.tool || r.partial || response["status"] != "completed" || len(outputs) != 1 || final.id == "" {
			return errors.New("ambiguous Codex review terminal output")
		}
		data, err := json.Marshal(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": outputs[0]})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "event: response.output_item.done\ndata: %s\n\n", data)
		if err == nil && r.stats != nil {
			r.stats.Restored.Add(1)
		}
		return err
	}
	return nil
}

// Only the fixed phase and kind labels enter the review diagnostic.
type reviewStreamError struct {
	err         error
	phase, kind string
}

func (e *reviewStreamError) Error() string { return e.err.Error() }
func (e *reviewStreamError) Unwrap() error { return e.err }
