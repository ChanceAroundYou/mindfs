package kanban

import (
	"context"
	"strings"
)

func objectSchema(properties map[string]any, required []string) map[string]any {
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func briefHasWorkflow(brief *SituationBrief, workflowID string) bool {
	if brief == nil {
		return false
	}
	for _, workflow := range brief.Workflows {
		if workflow.ID == workflowID {
			return true
		}
	}
	return false
}

// knowsWorkflow 用真实目录判定 workflow 是否可用，而不是拿 brief 里有没有目录
// 当代理：事件回合的 brief 不附目录，但目录本身就在库里，权威对任何回合同等
// （二十四章）。brief 命中即真；brief 没有时回源 WorkflowStore 查。
func (e *routerToolEnv) knowsWorkflow(workflowID string) bool {
	if e == nil {
		return false
	}
	if briefHasWorkflow(e.brief, workflowID) {
		return true
	}
	if e.workflows == nil || strings.TrimSpace(workflowID) == "" {
		return false
	}
	ok, err := e.workflows.WorkflowExists(context.Background(), workflowID)
	return err == nil && ok
}

// isRuntimeEventBrief 表示这是事件回合的 brief。事件回合的 brief 不附 workflow
// 目录（attachRouterEventBrief 清掉了世界摘要），重放校验里的 brief 快照检查对
// 它不成立——工具层已按真实目录校验过，这里跳过快照检查而不是按来源拒绝。
func isRuntimeEventBrief(brief *SituationBrief) bool {
	return brief != nil && brief.Event != nil
}
