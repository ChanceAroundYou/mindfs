package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"mindfs/server/internal/agent/types"
)

func routerWireTestSpecs() []types.ToolSpec {
	return []types.ToolSpec{{
		Name: "router_test", Description: "test",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}}
}

func TestRouterModelRequest(t *testing.T) {
	const body = `{
		"model":"gpt-6.3-astra","stream":true,"store":false,"reasoning":{"effort":"low"},
		"tools":[{"type":"function","name":"exec_command"}],"tool_choice":"required","parallel_tool_calls":true,
		"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"custom","name":"apply_patch"}]},
			{"type":"message","role":"user","content":"abc"},
			{"type":"function_call","name":"router_test","arguments":"{}","call_id":"call_a"},
			{"type":"function_call_output","call_id":"call_a","output":"test-OK"}]}`
	tools := routerWireTestSpecs()
	got, err := routerModelRequest(t.Context(), []byte(body), "gpt-6.3-astra", tools)
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	if err := json.Unmarshal(got, &req); err != nil {
		t.Fatal(err)
	}
	want := []any{map[string]any{"type": "function", "name": "router_test", "strict": false, "parameters": tools[0].InputSchema, "description": "test"}}
	if !reflect.DeepEqual(req["tools"], want) || req["parallel_tool_calls"] != false || req["tool_choice"] != "auto" ||
		len(req["input"].([]any)) != 3 || req["store"] != false || strings.Contains(string(got), "apply_patch") ||
		!strings.Contains(string(got), "test-OK") || !strings.Contains(string(got), `"effort":"low"`) {
		t.Fatalf("unexpected request %s", got)
	}
	for _, bad := range []string{
		"{}", "null", body + "{}", strings.Replace(body, "astra", "other", 1),
		strings.Replace(body, `"stream":true`, `"stream":false`, 1),
		strings.Replace(body, `"type":"message"`, `"type":"shell_call"`, 1),
		strings.Replace(body, `"type":"message"`, `"type":"message","tools":[]`, 1),
	} {
		if _, err := routerModelRequest(t.Context(), []byte(bad), "gpt-6.3-astra", tools); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

const wireAdded = `{"type":"response.output_item.added","item":{"type":"function_call","name":"router_test","id":"fc_1","arguments":"","call_id":"call_a"}}`
const wireDoneItem = `{"type":"function_call","name":"router_test","id":"fc_1","arguments":"{}","call_id":"call_a"}`

func TestCopyRouterEvents(t *testing.T) {
	const response = ": heartbeat\n\n" +
		"event: response.metadata\n" + `data: {"type":"response.metadata","metadata":{}}` + "\n\n" +
		"event: response.created\n" + `data: {"type":"response.created","response":{"id":"r1"}}` + "\n\n" +
		`data: {"type":"response.output_item.done","item":{"type":"reasoning","summary":[]}}` + "\n\n" +
		"data: " + wireAdded + "\n\n" +
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{}"}` + "\n\n" +
		`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","arguments":"{}"}` + "\n\n" +
		`data: {"type":"response.output_item.done","item":` + wireDoneItem + "}\n\n" +
		`data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"r1","output":[` + wireDoneItem + `,{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}}` + "\n\n" +
		"data: [DONE]\n\n"
	w := httptest.NewRecorder()
	if err := copyRouterEvents(t.Context(), w, strings.NewReader(response), routerWireTestSpecs()); err != nil {
		t.Fatal(err)
	}
	if !w.Flushed || w.Body.String() != response {
		t.Fatalf("bad event output %s", w.Body)
	}
}

func TestCopyRouterEventsRejectsUnregisteredItems(t *testing.T) {
	check := func(line string) {
		t.Helper()
		w := httptest.NewRecorder()
		if err := copyRouterEvents(t.Context(), w, strings.NewReader("data: "+line+"\n\n"), routerWireTestSpecs()); err == nil || w.Body.Len() != 0 {
			t.Fatalf("forwarded %s: err=%v body=%s", line, err, w.Body)
		}
	}
	for _, item := range []string{
		"null", "{}", `{"type":"shell_call"}`, `{"type":"custom_tool_call","name":"router_test"}`,
		`{"type":"mcp_call","name":"router_test"}`, `{"type":"function_call","name":"exec_command"}`,
		strings.Replace(wireDoneItem, "router_test", "router_unknown", 1),
		strings.Replace(wireDoneItem, `"name"`, `"namespace":"functions","name"`, 1),
		strings.Replace(wireDoneItem, `"name"`, `"name":"exec_command","name"`, 1),
	} {
		check(`{"type":"response.output_item.added","item":` + item + "}")
		check(`{"type":"response.output_item.done","item":` + item + "}")
		check(`{"type":"response.completed","response":{"output":[` + item + "]}}")
		check(`{"type":"response.created","response":{"output":[` + item + "]}}")
	}
	for _, payload := range []string{
		"not json", "null", `{"type":"response.output_item.done"}`, `{"type":"response.completed","response":{"output":{}}}`,
		`{"type":"response.custom_tool_call_input.delta"}`, `{"type":"response.function_call_arguments.delta","item_id":"fc_other","delta":"{}"}`,
		`{"type":"response.output_text.delta","item":{"type":"local_shell_call"}}`,
		`{"type":"response.output_text.delta","delta":"ok"}` + "\rdata: {}",
	} {
		check(payload)
	}
}

type routerFlushRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (w *routerFlushRecorder) Flush() {
	w.flushes++
	w.ResponseRecorder.Flush()
}

func TestCopyRouterEventsFrames(t *testing.T) {
	const msg = `data: {"type":"response.output_item.done","item":` + wireDoneItem + "}\n\n"
	const stop = `data: {"type":"response.completed","response":{"id":"r1"}}` + "\n\n"
	w := &routerFlushRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := copyRouterEvents(t.Context(), w, strings.NewReader(msg+stop), routerWireTestSpecs()); err != nil || w.flushes != 4 || w.Body.String() != msg+stop {
		t.Fatalf("done without added: err=%v flushes=%d body=%s", err, w.flushes, w.Body)
	}
	for _, bad := range []string{
		msg,
		"event: response.output_item.added\n" + msg + stop,
		"data: " + wireAdded + "\n" + msg + stop,
		strings.Replace(msg, `"arguments":"{}"`, `"arguments":"[]"`, 1) + stop,
		strings.Replace(msg, `"arguments":"{}"`, `"arguments":"{\"x\":1,\"x\":2}"`, 1) + stop,
		`data: {"type":"response.output_text.delta","delta":"ok","output":[{"type":"shell_call"}]}` + "\n\n" + stop,
		stop + msg,
	} {
		if err := copyRouterEvents(t.Context(), httptest.NewRecorder(), strings.NewReader(bad), routerWireTestSpecs()); err == nil {
			t.Fatalf("unexpectedly accepted %q", bad)
		}
	}
}

func TestProjectRouterWireTools(t *testing.T) {
	raw, err := os.ReadFile("../../mindfs/testdata/project_router_surface.json")
	if err != nil {
		t.Fatal(err)
	}
	var tools map[string]string
	if err = json.Unmarshal(raw, &tools); err != nil {
		t.Fatal(err)
	}
	tools["project_unknown"] = "invalid"
	for name := range tools {
		specs := routerWireTestSpecs()
		specs[0].Name = name
		body, err := routerModelRequest(t.Context(), []byte(`{"model":"test","stream":true,"input":[]}`), "test", specs)
		if name == "project_unknown" {
			if err == nil {
				t.Fatal("unknown project tool allowed")
			}
			continue
		}
		if err != nil || !strings.Contains(string(body), name) || !strings.Contains(string(body), `"strict":false`) {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
}

func TestReviewTerminalMessage(t *testing.T) {
	ctx := types.WithRouterOutputSchema(t.Context(), json.RawMessage(`{"type":"object"}`))
	const message = `{"id":"m","type":"message","role":"assistant","content":[{"type":"output_text","text":"whole"}]}`
	const done = `data: {"type":"response.output_item.done","item":` + message + "}\n\n"
	const end = "event: response.completed\n" + `data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[` + message + "]}}\n\n"
	const delta = `data: {"type":"response.output_text.delta","delta":"extra"}` + "\n\n"
	for _, tc := range []struct {
		name, input        string
		structured, reject bool
		count              int
	}{
		{"ordinary", end, false, false, 0},
		{"terminal", end, true, false, 1},
		{"mirror", done + end, true, false, 1},
		{"conflict", done + strings.Replace(end, "whole", "other", 1), true, true, 1},
		{"changed-id", done + strings.Replace(end, `"m"`, `"n"`, 1), true, true, 1},
		{"multiple", strings.Replace(end, message, message+","+message, 1), true, true, 0},
		{"fragment", delta + end, true, true, 0},
		{"commentary-relabel", strings.Replace(done, `"role":`, `"phase":"commentary","role":`, 1) + end, true, true, 1},
		{"refusal", strings.Replace(end, "output_text", "refusal", 1), true, true, 0},
		{"extra-part", strings.Replace(end, `"content":[`, `"content":[{"type":"output_text","text":"extra"},`, 1), true, true, 0},
		{"commentary", strings.Replace(end, `"role":`, `"phase":"commentary","role":`, 1), true, false, 0},
		{"incomplete", strings.Replace(end, `"status":"completed"`, `"status":"incomplete"`, 1), true, true, 0},
		{"tool", strings.Replace(end, message, wireDoneItem+","+message, 1), true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := t.Context()
			if tc.structured {
				turn = ctx
			}
			w := httptest.NewRecorder()
			err := copyRouterEvents(turn, w, strings.NewReader(tc.input), routerWireTestSpecs())
			body := w.Body.String()
			if (err != nil) != tc.reject || strings.Count(body, `"type":"response.output_item.done"`) != tc.count {
				t.Fatalf("err=%v body=%s", err, body)
			}
			if !tc.reject && !strings.HasSuffix(body, tc.input) {
				t.Fatalf("original terminal frame changed: %s", body)
			}
		})
	}
}

func TestReviewStreamTail(t *testing.T) {
	ctx := types.WithRouterOutputSchema(t.Context(), json.RawMessage(`{"type":"object"}`))
	const tool = `data: {"type":"response.output_item.done","item":` + wireDoneItem + "}\n\n"
	const end = "event: response.completed\n" + `data: {"type":"response.completed","response":{"status":"completed","output":[` + wireDoneItem + "]}}\n\n"
	const done = "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, body, phase, kind string
		readErr                 error
	}{
		{"clean", tool + end + ": keepalive\n\n" + done, "", "", nil},
		{"no-delimiter", tool + strings.TrimSuffix(end, "\n"), "tail", "truncated", io.ErrUnexpectedEOF},
		{"early-disconnect", tool, "stream", "disconnect", context.Canceled},
		{"tail-disconnect", tool + end, "tail", "disconnect", context.Canceled},
		{"tail-read", tool + end + done, "tail", "read", errors.New("private-test")},
		{"extra-label", tool + end + done + "event: response.created\n\n", "tail", "protocol", nil},
		{"duplicate-done", tool + end + done + done, "tail", "protocol", nil},
		{"extra-item", tool + end + done + tool, "tail", "protocol", nil},
		{"duplicate-terminal", tool + end + end, "tail", "protocol", nil},
		{"bad-field", tool + end + "invalid: private-test\n", "tail", "protocol", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var src io.Reader = strings.NewReader(tc.body)
			if tc.readErr != nil && tc.readErr != io.ErrUnexpectedEOF {
				src = io.MultiReader(src, iotest.ErrReader(tc.readErr))
			}
			w := httptest.NewRecorder()
			err := copyRouterEvents(ctx, w, src, routerWireTestSpecs())
			if tc.kind == "" {
				if err != nil || w.Body.String() != tool+end {
					t.Fatalf("bad success frame: %v", err)
				}
				return
			}
			var failure *reviewStreamError
			if !errors.As(err, &failure) || failure.phase != tc.phase || failure.kind != tc.kind ||
				tc.readErr != nil && !errors.Is(err, tc.readErr) || w.Body.String() != tool {
				t.Fatalf("wrong failure or premature completion: %v", err)
			}
		})
	}
}

func TestRouterOrdinaryTerminalMessage(t *testing.T) {
	const msg = `{"id":"m","type":"message","role":"assistant","phase":"final_answer","status":"completed","content":[{"type":"output_text","text":"whole"}]}`
	const done = `data: {"type":"response.output_item.done","item":` + msg + "}\n\n"
	const end = "event: response.completed\n" + `data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[` + msg + "]}}\n\n"
	for _, tc := range []struct {
		name, input string
		count       int
	}{
		{"terminal", end, 1},
		{"mirror", done + end, 1},
		{"delta", `data: {"type":"response.output_text.delta","item_id":"m","delta":"part"}` + "\n\n" + end, 1},
		{"multiple", strings.Replace(end, msg, msg+","+msg, 1), 0},
		{"tool", strings.Replace(end, msg, wireDoneItem+","+msg, 1), 0},
		{"commentary", strings.Replace(end, "final_answer", "commentary", 1), 0},
		{"unknown-phase", strings.Replace(end, `"phase":"final_answer",`, "", 1), 0},
		{"incomplete-message", strings.Replace(end, `"status":"completed"`, `"status":"in_progress"`, 1), 0},
		{"incomplete-response", strings.Replace(end, `"status":"completed"`, `"status":"incomplete"`, 1), 0},
		{"same-id-commentary", strings.Replace(done, "final_answer", "commentary", 1) + end, 1},
		{"missing-id", strings.Replace(end, `"id":"m",`, "", 1), 0},
		{"multi-part", strings.Replace(end, `"content":[`, `"content":[{"type":"output_text","text":"partial"},`, 1), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			if err := copyRouterEvents(t.Context(), w, strings.NewReader(tc.input), routerWireTestSpecs()); err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(w.Body.String(), `"type":"response.output_item.done"`); got != tc.count {
				t.Fatalf("got %d: %s", got, w.Body.String())
			}
		})
	}
}

func TestRouterBlankFinalSSE(t *testing.T) {
	const msg = `{"id":"m","type":"message","role":"assistant","phase":"final_answer","status":"completed","content":[{"type":"output_text","text":"whole"}]}`
	const done = "event: response.output_item.done\n" + `data: {"type":"response.output_item.done","item":` + msg + "}\n\n"
	const end = "event: response.completed\n" + `data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[` + msg + "]}}\n\n"
	const tool = `data: {"type":"response.output_item.done","item":` + wireDoneItem + "}\n\n"
	blank := strings.Replace(done, "whole", "  ", 1)
	for _, tc := range []struct{ name, before, terminal, want string }{
		{"blank", blank, end, "whole"},
		{"empty", strings.Replace(done, "whole", "", 1), end, "whole"},
		{"no-label", strings.TrimPrefix(blank, "event: response.output_item.done\n"), end, "whole"},
		{"changed-id", blank, strings.Replace(end, `"m"`, `"x"`, 1), ""},
		{"changed-phase", blank, strings.Replace(end, "final_answer", "commentary", 1), ""},
		{"commentary", strings.Replace(blank, "final_answer", "commentary", 1), end, ""},
		{"conflict", blank + strings.Replace(blank, `"m"`, `"x"`, 1), end, ""},
		{"already-sent", strings.Replace(done, "whole", "prior", 1), end, "prior"},
		{"tool", blank + tool, end, ""},
		{"structured", blank, end, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.name == "structured" {
				ctx = types.WithRouterOutputSchema(ctx, json.RawMessage(`{"type":"object"}`))
			}
			w := httptest.NewRecorder()
			err := copyRouterEvents(ctx, w, strings.NewReader(tc.before+tc.terminal), routerWireTestSpecs())
			if (tc.name == "structured") != (err != nil) {
				t.Fatalf("unexpected err %v", err)
			}
			body := w.Body.String()
			if tc.want == "whole" {
				if strings.Count(body, `"type":"response.output_item.done"`) != 1 || strings.Count(body, "whole") != 2 ||
					!strings.HasSuffix(body, tc.terminal) || !strings.Contains(body, "event: response.output_item.done\ndata: ") {
					t.Fatalf("expected one restored final before original terminal: %s", body)
				}
			} else if err == nil && body != tc.before+tc.terminal {
				t.Fatalf("changed conflicting response: %s", body)
			}
		})
	}
}

func TestRouterCompletedTextWithoutItemDone(t *testing.T) {
	const added = `data: {"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"m","role":"assistant","phase":"final_answer","status":"in_progress","content":[]}}` + "\n\n"
	const text = `data: {"type":"response.output_text.done","item_id":"m","output_index":1,"content_index":0,"text":"final text"}` + "\n\n"
	const complete = `data: {"type":"response.completed","response":{"status":"completed","output":[]}}` + "\n\n"
	const delta = `data: {"type":"response.output_text.delta","item_id":"m","output_index":1,"content_index":0,"delta":"part"}` + "\n\n"
	for name, prefix := range map[string]string{
		"one":         added + text,
		"part":        added + delta,
		"commentary":  strings.Replace(added, "final_answer", "commentary", 1) + text,
		"missing":     text,
		"ambiguous":   added + text + text,
		"wrong-id":    added + strings.Replace(text, `"m"`, `"x"`, 1),
		"wrong-index": added + strings.Replace(text, `"output_index":1`, `"output_index":2`, 1),
		"late-delta":  added + text + delta,
		"tool":        added + text + `data: {"type":"response.output_item.done","item":` + wireDoneItem + "}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			if err := copyRouterEvents(t.Context(), w, strings.NewReader(prefix+complete), routerWireTestSpecs()); err != nil {
				t.Fatal(err)
			}
			body := w.Body.String()
			if name == "one" {
				if strings.Count(body, `"text":"final text"`) != 2 || strings.Count(body, `"type":"response.output_item.done"`) != 1 || !strings.HasSuffix(body, complete) {
					t.Fatalf("missing final %q", body)
				}
			} else if body != prefix+complete {
				t.Fatalf("changed incomplete response %q", body)
			}
		})
	}
}
