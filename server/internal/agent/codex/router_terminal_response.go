package codex

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Each Responses request represents one step. Only a verified terminal item
// may supply a missing answer. Never synthesize a call or concatenate deltas.
type routerTerminalResponse struct {
	messageDone, tool   bool
	doneIDs             map[string]bool
	blankID, blankFrame string
	part                routerCompletedText
}

// Some providers finish the text part but omit both the item-done event
// and the response output. Trust only one explicitly final message with
// matching item and indices. A partial delta can never be the answer.
type routerCompletedText struct {
	id, text string
	index    json.Number
	invalid  bool
}

func (p *routerCompletedText) observe(event, item map[string]any) {
	switch event["type"] {
	case "response.output_item.added":
		if item["type"] != "message" {
			return
		}
		if p.id != "" {
			p.invalid = true
		}
		if item["phase"] != "final_answer" || item["role"] != "assistant" || item["status"] != "in_progress" {
			return
		}
		p.id, _ = item["id"].(string)
		p.index, _ = event["output_index"].(json.Number)
		n, err := p.index.Int64()
		if p.id == "" || err != nil || n < 0 {
			p.invalid = true
		}
	case "response.output_text.done", "response.output_text.delta":
		if p.id == "" {
			return
		}
		if p.text != "" || event["item_id"] != p.id || event["output_index"] != p.index || event["content_index"] != json.Number("0") {
			p.invalid = true
			return
		}
		if event["type"] == "response.output_text.done" {
			p.text, _ = event["text"].(string)
			if strings.TrimSpace(p.text) == "" {
				p.invalid = true
			}
		}
	case "response.refusal.done", "response.refusal.delta":
		p.invalid = true
	}
}

// Hold one empty final until the next event. Preserve the original frame if
// the terminal output cannot replace it unambiguously.
func (r *routerTerminalResponse) flushBlank(w io.Writer) error {
	if r.blankFrame == "" {
		return nil
	}
	_, err := io.WriteString(w, r.blankFrame+"\n\n")
	r.blankID, r.blankFrame = "", ""
	r.messageDone = true
	return err
}

func routerFinalPart(item map[string]any) (string, string, bool) {
	id, _ := item["id"].(string)
	parts, _ := item["content"].([]any)
	if id == "" || item["role"] != "assistant" || item["phase"] != "final_answer" || item["status"] != "completed" || len(parts) != 1 {
		return "", "", false
	}
	part, _ := parts[0].(map[string]any)
	text, ok := part["text"].(string)
	return id, strings.TrimSpace(text), ok && part["type"] == "output_text"
}

func (r *routerTerminalResponse) observe(w io.Writer, event map[string]any, line string) (bool, error) {
	if event["type"] == "response.completed" {
		response, _ := event["response"].(map[string]any)
		return false, r.complete(w, response)
	}
	if err := r.flushBlank(w); err != nil {
		return false, err
	}
	item, _ := event["item"].(map[string]any)
	r.part.observe(event, item)
	if item["type"] == "function_call" {
		r.tool = true
	}
	if event["type"] != "response.output_item.done" || item["type"] != "message" {
		return false, nil
	}
	if id, text, ok := routerFinalPart(item); ok && text == "" && !r.tool && !r.messageDone && !r.doneIDs[id] {
		r.blankID, r.blankFrame = id, line
		return true, nil
	}
	if r.doneIDs == nil {
		r.doneIDs = make(map[string]bool)
	}
	if id, ok := item["id"].(string); ok {
		r.doneIDs[id] = true
	}
	if item["phase"] != "commentary" {
		r.messageDone = true
	}
	return false, nil
}

func (r *routerTerminalResponse) complete(w io.Writer, response map[string]any) error {
	if response["status"] != "completed" || r.tool || r.messageDone {
		return r.flushBlank(w)
	}
	outputs, _ := response["output"].([]any)
	var final map[string]any
	var index int
	for i, raw := range outputs {
		item, _ := raw.(map[string]any)
		if item["type"] == "function_call" {
			return r.flushBlank(w)
		}
		if item["type"] != "message" || item["phase"] == "commentary" {
			continue
		}
		id, text, ok := routerFinalPart(item)
		if final != nil || !ok || text == "" || r.doneIDs[id] || r.blankID != "" && id != r.blankID {
			return r.flushBlank(w)
		}
		final, index = item, i
	}
	if final == nil {
		p := r.part
		if len(outputs) != 0 || p.invalid || p.text == "" || r.doneIDs[p.id] || r.blankID != "" {
			return r.flushBlank(w)
		}
		i, _ := p.index.Int64()
		index = int(i)
		final = map[string]any{"id": p.id, "type": "message", "role": "assistant", "status": "completed", "phase": "final_answer",
			"content": []any{map[string]any{"type": "output_text", "text": p.text, "annotations": []any{}}}}
	}
	data, err := json.Marshal(map[string]any{"type": "response.output_item.done", "output_index": index, "item": final})
	if err != nil {
		return err
	}
	r.blankFrame, r.blankID = "", ""
	_, err = fmt.Fprintf(w, "event: response.output_item.done\ndata: %s\n\n", data)
	return err
}
