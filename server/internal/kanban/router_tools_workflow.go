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
		Description: "只读：按 id 读目录里一条 Workflow 的静态定义（图、参数、结构、元数据与历史使用/完成摘要）和 revision；不带 workflow_id 时列出本任务可用的 Workflow 清单。要用 router_edit_workflow 原地保存时，先用它拿到 base_revision。",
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
			rootID := ""
			if e.store != nil {
				rootID = e.store.root.ID
			}
			if rootID == "" && e.brief != nil && strings.TrimSpace(e.brief.Task.RootID) != "" {
				rootID = e.brief.Task.RootID
			}
			id := strings.TrimSpace(args.WorkflowID)
			if id == "" {
				metas, err := e.workflows.ListAvailable(ctx)
				if err != nil {
					return "", err
				}
				items := make([]workflowTemplateSummary, 0, len(metas))
				for _, meta := range metas {
					if meta == nil {
						continue
					}
					summary, serr := workflowTemplateForRouter(ctx, e.workflows, e.store, rootID, meta.ID)
					if serr != nil {
						summary = workflowTemplateSummary{ID: meta.ID, Name: meta.Name, Description: meta.Description, UseCases: meta.UseCases, Tags: meta.Tags, Parameters: meta.Parameters, SourceRunID: meta.SourceRunID}
					}
					items = append(items, summary)
				}
				out, err := json.Marshal(map[string]any{"workflows": items})
				if err != nil {
					return "", err
				}
				return string(out), nil
			}
			summary, err := workflowTemplateForRouter(ctx, e.workflows, e.store, rootID, id)
			if err != nil {
				return "", fmt.Errorf("get workflow %s: %w", id, err)
			}
			out, err := json.Marshal(summary)
			if err != nil {
				return "", err
			}
			return string(out), nil
		},
	}
}
