package main

import (
	"context"
	"net/http"
	"net/url"

	"mindfs/internal/mcpserver"
)

func (m *mcpToolset) archiveTool(name, description string, archived bool) mcpserver.Tool {
	return mcpserver.Tool{Name: name, Description: description, InputSchema: mcpSchema([]string{"task_id"}, map[string]any{
		"task_id": mcpString("任务 ID"), "root_id": mcpString("已登记的项目根 ID，可选"), "node": mcpString("目标节点，可选"),
	}), Call: func(ctx context.Context, args map[string]any) (any, error) {
		id, err := mcpRequired(args, "task_id")
		if err != nil {
			return nil, err
		}
		root, node := m.scope(args)
		body := map[string]any{"archived": archived}
		setQueryBody(body, "root_id", root)
		return m.call(ctx, http.MethodPost, sessionGatewayPath("tasks", url.PathEscape(id)+"/archive", node), body)
	}}
}
