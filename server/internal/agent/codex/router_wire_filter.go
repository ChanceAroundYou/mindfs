package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"mindfs/server/internal/agent/types"
)

// Router 的 app-server 可能把内置工具与动态工具一起编码为 additional_tools。
// 只采用本回合服务端登记的定义，不合并 CLI 或上游给出的工具面。
func routerModelRequest(ctx context.Context, body []byte, model string, tools []types.ToolSpec) ([]byte, error) {
	req, err := routerWireObject(body)
	if err != nil || strings.TrimSpace(model) == "" || req["model"] != model || req["stream"] != true {
		return nil, errors.New("router requires a streaming request for its configured model")
	}
	filter, err := newRouterWireFilter(tools)
	if err != nil {
		return nil, err
	}
	input, ok := req["input"].([]any)
	if !ok {
		return nil, errors.New("router requires an input array")
	}
	kept := make([]any, 0, len(input))
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("invalid router input item")
		}
		if item["type"] == "additional_tools" {
			continue
		}
		if _, exists := item["tools"]; exists {
			return nil, errors.New("unexpected router input tools")
		}
		switch item["type"] {
		case "message", "reasoning", "function_call_output":
		case "function_call":
			if err := filter.checkItem(item, true); err != nil {
				return nil, err
			}
		default:
			return nil, errors.New("unsupported router input item")
		}
		kept = append(kept, item)
	}
	defs := make([]any, 0, len(tools))
	for _, spec := range tools {
		if spec.InputSchema == nil {
			return nil, errors.New("missing router tool schema")
		}
		defs = append(defs, map[string]any{
			// Responses defaults can normalize omitted strict to all fields required.
			// Our shared tool contracts intentionally contain optional selectors.
			"type": "function", "name": spec.Name, "strict": false,
			"description": spec.Description, "parameters": spec.InputSchema,
		})
	}
	delete(req, "additional_tools")
	req["input"], req["tools"] = kept, defs
	req["parallel_tool_calls"], req["tool_choice"] = false, "auto"
	if stats := types.ReviewOutputFromContext(ctx); stats != nil {
		stats.Requests.Add(1)
		text, _ := req["text"].(map[string]any)
		format, _ := text["format"].(map[string]any)
		if format["type"] == "json_schema" && format["strict"] == true {
			stats.Strict.Add(1)
		}
	}
	return json.Marshal(req)
}

type routerWireFilter struct {
	names map[string]bool
	calls map[string]string // 只允许已校验过的 item 继续发送参数片段
}

func newRouterWireFilter(tools []types.ToolSpec) (*routerWireFilter, error) {
	f := &routerWireFilter{names: make(map[string]bool), calls: make(map[string]string)}
	for _, spec := range tools {
		if !validRouterName(spec.Name) || f.names[spec.Name] {
			return nil, errors.New("invalid or duplicate router function")
		}
		f.names[spec.Name] = true
	}
	return f, nil
}

// Responses SSE 每个 data 行是一个 JSON 对象。先验再写，保留空行、心跳和
// event 标签；禁止用额外 CR 或多行拼接让下游解析出不同的事件。
func copyRouterEvents(ctx context.Context, w http.ResponseWriter, r io.Reader, tools []types.ToolSpec) (err error) {
	filter, err := newRouterWireFilter(tools)
	if err != nil {
		return err
	}
	controller := http.NewResponseController(w)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 8192), 8<<20)
	structured := types.RouterOutputSchemaFromContext(ctx) != nil
	review := reviewResponse{stats: types.ReviewOutputFromContext(ctx)}
	ordinary := routerTerminalResponse{}
	var event, completion string
	var dataSeen, terminal, delimited, doneSeen bool
	phase, kind := "stream", "protocol"
	if structured {
		defer func() {
			if err != nil {
				if errors.Is(err, io.ErrUnexpectedEOF) {
					kind = "truncated"
				} else if errors.Is(err, context.Canceled) {
					kind = "disconnect"
				}
				err = &reviewStreamError{err, phase, kind}
			}
		}()
	}
	for scanner.Scan() {
		line := scanner.Text()
		if strings.ContainsRune(line, '\r') || !utf8.ValidString(line) {
			return errors.New("invalid router SSE line")
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch {
		case line == "":
			if ordinary.blankFrame != "" && dataSeen {
				event, dataSeen = "", false
				continue
			}
			if completion != "" {
				delimited = true
			}
			event, dataSeen = "", false
		case strings.HasPrefix(line, ":"), field == "id", field == "retry":
		case field == "event" && !dataSeen && event == "":
			if completion != "" {
				return errors.New("unexpected event after router stream ended")
			}
			if !routerWireEventType(value) {
				return errors.New("unsupported router SSE event")
			}
			event = value
			if event != "response.completed" {
				if err := ordinary.flushBlank(w); err != nil {
					return err
				}
			}
			// Hold the label until any missing item event has been forwarded.
			if event == "response.completed" || !structured && event == "response.output_item.done" {
				continue
			}
		case field == "data" && !dataSeen:
			dataSeen = true
			if value == "[DONE]" {
				if !terminal {
					return errors.New("router stream ended before a terminal event")
				}
				if structured && doneSeen {
					return errors.New("duplicate router stream end marker")
				}
				doneSeen = true
			} else {
				if terminal {
					return errors.New("unexpected event after router stream ended")
				}
				payload, err := routerWireObject([]byte(value))
				if err != nil {
					return err
				}
				if err := filter.checkEvent(event, payload); err != nil {
					return err
				}
				switch payload["type"] {
				case "response.output_text.delta", "response.function_call_arguments.delta", "response.reasoning_summary_text.delta", "response.output_item.done":
					types.ObserveProjectEvent(ctx)
				}
				if !structured {
					if event == "response.completed" || event == "response.output_item.done" {
						line = "event: " + event + "\n" + line
					}
					hold, err := ordinary.observe(w, payload, line)
					if err != nil {
						return err
					}
					if hold {
						continue
					}
				}
				if structured {
					if err := review.observe(w, payload); err != nil {
						return err
					}
					if payload["type"] == "response.completed" {
						if event == "response.completed" {
							line = "event: response.completed\n" + line
						}
						completion = line
						phase = "tail"
					}
				}
				switch payload["type"] {
				case "response.completed", "response.failed", "response.incomplete", "error":
					terminal = true
				}
			}
		default:
			return errors.New("invalid router SSE field")
		}
		// Codex closes this HTTP request as soon as it sees response.completed.
		// Keep only that frame until clean EOF. Validate the entire trailer above,
		// including events after [DONE], without buffering arbitrary heartbeats.
		if completion != "" {
			continue
		}
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			kind = "write"
			return err
		}
		if err := controller.Flush(); err != nil {
			kind = "write"
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		kind = "read"
		return err
	}
	if !terminal || completion != "" && !delimited {
		return io.ErrUnexpectedEOF
	}
	if completion != "" {
		phase, kind = "completion", "write"
		if _, err := io.WriteString(w, completion+"\n\n"); err != nil {
			return err
		}
		return controller.Flush()
	}
	return nil
}

func routerWireEventType(kind string) bool {
	switch kind {
	case "response.metadata", "response.created", "response.queued", "response.in_progress", "response.completed",
		"response.failed", "response.incomplete", "error",
		"response.output_item.added", "response.output_item.done",
		"response.function_call_arguments.delta", "response.function_call_arguments.done",
		"response.content_part.added", "response.content_part.done",
		"response.output_text.delta", "response.output_text.done", "response.output_text.annotation.added",
		"response.refusal.delta", "response.refusal.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done",
		"response.reasoning_text.delta", "response.reasoning_text.done",
		"response.reasoning.delta", "response.reasoning.done":
		return true
	}
	return false
}

func (f *routerWireFilter) checkEvent(event string, data map[string]any) error {
	kind, _ := data["type"].(string)
	if !routerWireEventType(kind) || (event != "" && kind != event) {
		return errors.New("unsupported or mismatched router event")
	}
	if _, ok := data["namespace"]; ok {
		return errors.New("namespaced router event denied")
	}
	if _, ok := data["output"]; ok {
		return errors.New("unexpected router event output")
	}
	item, hasItem := data["item"]
	resp, hasResp := data["response"]
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		if hasResp {
			return errors.New("unexpected response on output item")
		}
		return f.checkItem(item, kind == "response.output_item.done")
	case "response.created", "response.queued", "response.in_progress", "response.completed", "response.failed", "response.incomplete":
		response, ok := resp.(map[string]any)
		if !ok || hasItem {
			return errors.New("invalid router response")
		}
		if raw, exists := response["output"]; exists {
			items, ok := raw.([]any)
			if !ok {
				return errors.New("invalid router response output")
			}
			for _, out := range items {
				if err := f.checkItem(out, kind == "response.completed"); err != nil {
					return err
				}
			}
		}
		return nil
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		id, _ := data["item_id"].(string)
		name := f.calls[id]
		if n, ok := data["name"]; name == "" || (ok && n != name) {
			return errors.New("unregistered router function arguments")
		}
		field := "delta"
		if kind == "response.function_call_arguments.done" {
			field = "arguments"
		}
		args, ok := data[field].(string)
		if !ok {
			return errors.New("invalid router function arguments")
		}
		if field == "arguments" {
			if _, err := routerWireObject([]byte(args)); err != nil {
				return errors.New("invalid router function arguments")
			}
		}
	}
	if hasItem || hasResp {
		return errors.New("unexpected router event payload")
	}
	return nil
}

func (f *routerWireFilter) checkItem(raw any, done bool) error {
	item, ok := raw.(map[string]any)
	if !ok {
		return errors.New("invalid router output item")
	}
	if _, ok := item["namespace"]; ok {
		return errors.New("namespaced router item denied")
	}
	switch item["type"] {
	case "message", "reasoning":
		return nil
	case "function_call":
		name, _ := item["name"].(string)
		id, _ := item["id"].(string)
		callID, _ := item["call_id"].(string)
		args, ok := item["arguments"].(string)
		if !f.names[name] || callID == "" || !ok {
			return errors.New("unregistered or malformed router function call")
		}
		if done {
			if _, err := routerWireObject([]byte(args)); err != nil {
				return errors.New("invalid router function arguments")
			}
		}
		if id != "" {
			if prev, exists := f.calls[id]; exists && prev != name {
				return errors.New("router function name changed")
			}
			f.calls[id] = name
		}
		return nil
	}
	return errors.New("unsupported router output item")
}

// SSE 按原文转发，必须拒绝重复键，以免两端对 type/name 等字段取不同值。
// 数字保留原精度，深度和单行长度都有限制。
func routerWireObject(raw []byte) (map[string]any, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, errors.New("invalid router JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, err := routerWireValue(dec, 0)
	if err != nil {
		return nil, err
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("router JSON object required")
	}
	return obj, nil
}

func routerWireValue(dec *json.Decoder, depth int) (any, error) {
	if depth > 128 {
		return nil, errors.New("router JSON too deep")
	}
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		obj := make(map[string]any)
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name := key.(string) // json.Valid + 对象键
			if _, exists := obj[name]; exists {
				return nil, fmt.Errorf("duplicate router JSON field at depth %d", depth)
			}
			obj[name], err = routerWireValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return obj, err
	case json.Delim('['):
		arr := []any{}
		for dec.More() {
			v, err := routerWireValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err = dec.Token()
		return arr, err
	default:
		return token, nil
	}
}
