package main

import (
	"fmt"
	"strings"
)

type taskCreateOptions struct {
	name, agent, model, effort string
	workflow, workflowVersion  string
	deferStart, worktree       bool
}

func buildTaskCreateBody(input, root string, options taskCreateOptions) (map[string]any, error) {
	if strings.TrimSpace(input) == "" {
		return nil, fmt.Errorf("input is required")
	}
	choice, versionID, err := normalizeWorkflowSelection(options.workflow, options.workflowVersion)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"input": input}
	setQueryBody(body, "root_id", strings.TrimSpace(root))
	setQueryBody(body, "name", strings.TrimSpace(options.name))
	setQueryBody(body, "agent", strings.TrimSpace(options.agent))
	setQueryBody(body, "model", strings.TrimSpace(options.model))
	setQueryBody(body, "effort", strings.TrimSpace(options.effort))
	if options.deferStart {
		body["start_immediately"] = false
	}
	setQueryBody(body, "workflow_choice", choice)
	setQueryBody(body, "workflow_version_id", versionID)
	if options.worktree {
		body["create_worktree"] = true
	}
	return body, nil
}

func taskCreateMCPProperties() map[string]any {
	return map[string]any{
		"input":               mcpString("任务要求"),
		"name":                mcpString("任务显示名，可选"),
		"agent":               mcpString("执行 agent，可选：codex 或 claude；未指定时自动选择"),
		"model":               mcpString("模型 ID，可选；仅在 agent 运行时绑定允许时生效"),
		"effort":              mcpString("推理强度，可选；不填使用运行时默认"),
		"defer":               map[string]any{"type": "boolean", "description": "true 时只创建任务，不立即启动"},
		"workflow":            mcpString("选择 empty|specified|disabled 或 <id>:draft-rN / <id>:vN；不填时默认单 Worker"),
		"workflow_version_id": mcpString("workflow 版本引用；单独指定时按 specified 处理"),
		"worktree":            map[string]any{"type": "boolean", "description": "是否用独立 worktree 执行"},
		"root_id":             mcpString("已登记的项目根 ID，可选，默认取 CLI 配置"),
		"node":                mcpString("目标节点，可选"),
	}
}

func taskMessageMCPProperties() map[string]any {
	return map[string]any{
		"task_id":             mcpString("任务 ID"),
		"body":                mcpString("留言正文"),
		"agent":               mcpString("指定 agent，可选"),
		"workflow":            mcpString("workflow 选择：empty|specified|disabled，或版本引用 <id>:draft-rN / <id>:vN（自动补 specified）"),
		"workflow_version_id": mcpString("workflow 版本引用 <id>:draft-rN / <id>:vN；workflow=specified 时指定"),
		"wait":                map[string]any{"type": "boolean", "description": "不可用：任务留言没有等待能力，true 会返回 wait_unavailable"},
		"timeout":             mcpString("仅与 wait 配对；等待能力未实现，请求即返回 wait_unavailable"),
		"root_id":             mcpString("已登记的项目根 ID，可选"),
		"node":                mcpString("目标节点，可选"),
	}
}

func validateTaskArgs(tool string, args, properties map[string]any) error {
	for key, value := range args {
		property, ok := properties[key].(map[string]any)
		if !ok {
			return fmt.Errorf("unknown %s argument %q", tool, key)
		}
		var valid bool
		switch property["type"] {
		case "string":
			_, valid = value.(string)
		case "boolean":
			_, valid = value.(bool)
		}
		if !valid {
			return fmt.Errorf("%s argument %q must be a %s", tool, key, property["type"])
		}
	}
	return nil
}

func validateMCPTaskCreateArgs(args map[string]any) (taskCreateOptions, error) {
	var options taskCreateOptions
	if err := validateTaskArgs("task_create", args, taskCreateMCPProperties()); err != nil {
		return options, err
	}
	options.name = argString(args, "name")
	options.agent = argString(args, "agent")
	options.model = argString(args, "model")
	options.effort = argString(args, "effort")
	options.workflow = argString(args, "workflow")
	options.workflowVersion = argString(args, "workflow_version_id")
	options.deferStart = args["defer"] == true
	options.worktree = args["worktree"] == true
	return options, nil
}
