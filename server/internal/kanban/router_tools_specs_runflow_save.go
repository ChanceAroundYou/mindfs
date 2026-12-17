package kanban

import (
	"context"
	"encoding/json"
	"errors"
)

// requestSaveWorkflowTool 是 Runflow 另存的发起端工具（Runflow 改造任务 7）。
// 它只落一张待批准卡：批准绑定 Runflow 当前 revision 与图摘要，只有用户在
// CLI/UI 上决议；Router 没有任何批准/拒绝工具。
func (e *routerToolEnv) requestSaveWorkflowTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_request_save_workflow_from_runflow",
		Object: RouterToolWorkflow,
		Action: "request_save_workflow_from_runflow",
		Description: "发起「把当前 Runflow 的运行图另存为新 Workflow」的审批请求。只能发起，不能批准：" +
			"审批卡钉住 Runflow 当前 revision 与图摘要，只有用户在 CLI/UI 上决议；Runflow 之后被编辑则批准失效。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"name": map[string]any{"type": "string", "description": "新 Workflow 的名称（可选，缺省用 Runflow id 生成）"},
		}, nil),
		Handler: func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Name string `json:"name"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &in); err != nil {
					return "", errors.New("invalid arguments: name must be a string")
				}
			}
			action := RouterAction{
				Kind:         RouterActionRequestWorkflowSave,
				WorkflowName: in.Name,
			}
			return e.record(action)
		},
	}
}
