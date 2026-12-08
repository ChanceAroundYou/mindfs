// Package mcpserver implements the minimal stdio MCP (JSON-RPC 2.0) surface
// MindFS exposes to harnesses: initialize / ping / tools/list / tools/call.
//
// 每条消息一行 JSON（MCP stdio transport），不写日志到 stdout——stdout 只
// 承载协议消息。
package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Tool is one callable MCP tool. Call returns a JSON-marshalable value; the
// value is serialized into the text content block.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	Call        func(ctx context.Context, args map[string]any) (any, error)
}

// Server serves the MCP protocol over a reader/writer pair.
type Server struct {
	Name    string
	Version string
	Tools   []Tool
}

const protocolVersion = "2024-11-05"

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve reads newline-delimited JSON-RPC messages until EOF.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	w := bufio.NewWriter(out)
	defer w.Flush()

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if err := writeMessage(w, nil, nil, &rpcError{Code: -32700, Message: "parse error"}); err != nil {
				return err
			}
			continue
		}
		resp, errResp := s.handle(ctx, req)
		notification := len(req.ID) == 0 || string(req.ID) == "null"
		if notification {
			continue
		}
		if err := writeMessage(w, req.ID, resp, errResp); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return w.Flush()
}

func (s *Server) handle(ctx context.Context, req request) (any, *rpcError) {
	switch strings.TrimSpace(req.Method) {
	case "initialize":
		return map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools := make([]map[string]any, 0, len(s.Tools))
		for _, tool := range s.Tools {
			entry := map[string]any{"name": tool.Name, "description": tool.Description}
			if tool.InputSchema != nil {
				entry["inputSchema"] = tool.InputSchema
			} else {
				entry["inputSchema"] = map[string]any{"type": "object"}
			}
			tools = append(tools, entry)
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, &rpcError{Code: -32602, Message: "invalid params"}
			}
		}
		tool := s.findTool(params.Name)
		if tool == nil {
			return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool %q", params.Name)}
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		value, err := tool.Call(ctx, params.Arguments)
		if err != nil {
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			}, nil
		}
		text, err := json.Marshal(value)
		if err != nil {
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": "encode result: " + err.Error()}},
				"isError": true,
			}, nil
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(text)}},
		}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
}

func (s *Server) findTool(name string) *Tool {
	name = strings.TrimSpace(name)
	for i := range s.Tools {
		if s.Tools[i].Name == name {
			return &s.Tools[i]
		}
	}
	return nil
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func writeMessage(w *bufio.Writer, id json.RawMessage, result any, errResp *rpcError) error {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	payload, err := json.Marshal(response{JSONRPC: "2.0", ID: id, Result: result, Error: errResp})
	if err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	if err := w.WriteByte('\n'); err != nil {
		return err
	}
	return w.Flush()
}