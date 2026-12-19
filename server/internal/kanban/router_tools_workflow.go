package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// router_inspect_workflow 是 workflow 对象的只读半边：读控制面目录里的静态定义。
// 返回的 revision 就是 router_edit_workflow 原地保存要带的 base_revision ——
// inspect/edit 是结构相似、各自校验的一对。

func (e *routerToolEnv) inspectWorkflowTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_inspect_workflow",
		Object:      RouterToolWorkflow,
		Action:      "inspect_workflow",
		Description: "只读：按 id 读目录里一条 Workflow 静态定义的图与 revision；不带 workflow_id 时列出本任务可用的 Workflow 清单。要用 router_edit_workflow 原地保存时，先用它拿到 base_revision。",
		Class:       RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"workflow_id": map[string]any{"type": "string", "description": "可选；目录里的条目 id，省略则列出可用 Workflow"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				WorkflowID string `json:"workflow_id"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if e.workflows == nil {
				return "", errors.New("workflow store unavailable")
			}
			id := strings.TrimSpace(args.WorkflowID)
			if id == "" {
				out, err := json.Marshal(map[string]any{"workflows": briefWorkflows(ctx, e.workflows)})
				if err != nil {
					return "", err
				}
				return string(out), nil
			}
			wf, err := e.workflows.GetWorkflow(ctx, id)
			if err != nil {
				return "", fmt.Errorf("get workflow %s: %w", id, err)
			}
			payload := map[string]any{
				"id":         wf.ID,
				"name":       wf.Name,
				"revision":   wf.Revision,
				"author":     wf.Author,
				"updated_at": wf.UpdatedAt,
				"graph":      wf.Graph,
			}
			out, err := json.Marshal(payload)
			if err != nil {
				return "", err
			}
			return string(out), nil
		},
	}
}
