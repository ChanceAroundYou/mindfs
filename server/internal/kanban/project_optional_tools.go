package kanban

import (
	"encoding/json"

	agenttypes "mindfs/server/internal/agent/types"
)

// Omit malformed optional tools before the SDK sees the turn. The SDK still
// checks the entire resulting binding, including permissions and handler identity.
// Never substitute a similarly named task tool, or make an unknown tool callable.
func availableProjectTools(tools []RouterToolSpec) ([]RouterToolSpec, map[string]string) {
	count := make(map[string]int, len(tools))
	for _, t := range tools {
		count[t.Name]++
	}
	out := make([]RouterToolSpec, 0, len(tools))
	unavailable := map[string]string{}
	for _, t := range tools {
		read, write := agenttypes.ProjectToolClass(t.Name)
		switch {
		case count[t.Name] != 1:
			unavailable[t.Name] = "duplicate_binding"
		case !read && !write:
			unavailable[t.Name] = "unregistered_tool"
		case t.Handler == nil:
			unavailable[t.Name] = "handler_missing"
		case (read && t.Class != RouterToolRead) || (write && t.Class != RouterToolWrite) ||
			(read && (t.Destructive || t.Mutability == RouterToolMutable)):
			unavailable[t.Name] = "tool_class_mismatch"
		case t.Name == "router_read_resource" && t.Action != "read_project_resource" || t.Name == "router_view_image" && t.Action != "view_image":
			unavailable[t.Name] = "wrong_tool_scope"
		default:
			if _, err := json.Marshal(t.InputSchema); err != nil || t.InputSchema == nil || t.InputSchema["type"] != "object" {
				unavailable[t.Name] = "invalid_schema"
				continue
			}
			out = append(out, t)
		}
	}
	return out, unavailable
}
