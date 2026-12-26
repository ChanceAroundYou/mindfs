package codex

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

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
	got, err := routerModelRequest([]byte(body), "gpt-6.3-astra", tools)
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
		if _, err := routerModelRequest([]byte(bad), "gpt-6.3-astra", tools); err == nil {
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
	if err := copyRouterEvents(w, strings.NewReader(response), routerWireTestSpecs()); err != nil {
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
		if err := copyRouterEvents(w, strings.NewReader("data: "+line+"\n\n"), routerWireTestSpecs()); err == nil || w.Body.Len() != 0 {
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
	if err := copyRouterEvents(w, strings.NewReader(msg+stop), routerWireTestSpecs()); err != nil || w.flushes != 4 || w.Body.String() != msg+stop {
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
		if err := copyRouterEvents(httptest.NewRecorder(), strings.NewReader(bad), routerWireTestSpecs()); err == nil {
			t.Fatalf("unexpectedly accepted %q", bad)
		}
	}
}

func TestProjectRouterWireTools(t *testing.T) {
	for _, name := range []string{"project_find_files", "project_tasks", "project_create_task", "project_record_acceptance", "project_request_repair", "project_complete_task", "project_archive_task", "project_control_node", "project_review", "project_schedule_check", "project_control_run", "project_unknown"} {
		specs := routerWireTestSpecs()
		specs[0].Name = name
		body, err := routerModelRequest([]byte(`{"model":"test","stream":true,"input":[]}`), "test", specs)
		if name == "project_unknown" {
			if err == nil {
				t.Fatal("unknown project tool allowed")
			}
			continue
		}
		if err != nil || !strings.Contains(string(body), name) {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
}
