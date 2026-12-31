package mindfs

import (
	"context"
	"encoding/json"
	"testing"
)

func TestProjectToolFailureIsLocal(t *testing.T) {
	good := RouterToolSpec{Name: "router_read_file", InputSchema: objectSchema(nil, nil), Class: RouterToolRead, Handler: func(context.Context, json.RawMessage) (string, error) { return "ok", nil }}
	dup, invalid, unknown, missing, wrong := good, good, good, good, good
	dup.Name = "router_read_log"
	invalid.Name, invalid.InputSchema = "router_search_code", map[string]any{"type": "object", "invalid": make(chan int)}
	unknown.Name = "unregistered"
	missing.Name, missing.Handler = "router_readonly_shell", nil
	wrong.Name = "project_create_task"
	for range 2 {
		unknownDuplicate := unknown
		tools, blocked := availableProjectTools([]RouterToolSpec{dup, invalid, unknown, unknownDuplicate, good, dup, missing, wrong})
		if len(tools) != 1 || tools[0].Name != good.Name || len(blocked) != 5 || blocked[missing.Name] != "handler_missing" || blocked[wrong.Name] != "tool_class_mismatch" || blocked[unknown.Name] != "duplicate_binding" || blocked[dup.Name] != "duplicate_binding" || blocked[invalid.Name] != "invalid_schema" {
			t.Fatalf("tools=%v blocked=%v", tools, blocked)
		}
	}
}
