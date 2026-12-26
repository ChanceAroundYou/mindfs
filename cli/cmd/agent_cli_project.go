package main

import (
	"io"
	"net/http"
	"strings"
)

const agentCLIProjectUsage = `usage:
  mindfs project status --root <id>
  mindfs project select --root <id> --agent <codex|claude> --model <id> [--effort <level|default>]
  mindfs project create-task --root <id> [--name <名称>] [--worktree] <任务要求...>

本机项目对话选型与新任务接管。选型只影响目标项目；执行仍须按原审批卡批准。
若返回 project_handoff_pending，请核对原任务的接管状态，不要重建。
`

func agentCLIProject(args []string, c *agentCLIClient, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return usageErr(stderr, agentCLIProjectUsage)
	}
	if args[0] == "--help" || args[0] == "help" || args[0] == "-h" {
		io.WriteString(stdout, agentCLIProjectUsage)
		return exitOK
	}
	if c.node != "" || strings.TrimSpace(c.root) == "" {
		return usageErr(stderr, agentCLIProjectUsage)
	}
	path := func(suffix string) string {
		return withQuery(sessionGatewayPath("project", suffix, ""), rootQuery(c.root))
	}
	var agent, model, name, effort string
	var tree bool
	flags := map[string]*string{}
	switches := map[string]*bool{}
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return usageErr(stderr, agentCLIProjectUsage)
		}
		return kanbanRequest(c, http.MethodGet, path(""), nil, false, stdout, stderr)
	case "select":
		flags["--agent"] = &agent
		flags["--model"] = &model
		flags["--effort"] = &effort
	case "create-task":
		flags["--name"] = &name
		switches["--worktree"] = &tree
	default:
		return usageErr(stderr, agentCLIProjectUsage)
	}
	pos, err := parseKanbanArgs(args[1:], agentCLIProjectUsage, flags, switches)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	if args[0] == "select" {
		if len(pos) != 0 || (agent != "codex" && agent != "claude") || strings.TrimSpace(model) == "" {
			return usageErr(stderr, agentCLIProjectUsage)
		}
		payload := map[string]string{"agent": agent, "model": model}
		if effort != "" {
			if effort == "default" {
				effort = ""
			}
			payload["effort"] = effort
		}
		return kanbanRequest(c, http.MethodPost, path("select"), payload, false, stdout, stderr)
	}
	input := strings.Join(pos, " ")
	if strings.TrimSpace(input) == "" {
		return usageErr(stderr, agentCLIProjectUsage)
	}
	return kanbanRequest(c, http.MethodPost, path("tasks"), map[string]any{"input": input, "name": name, "create_worktree": tree}, false, stdout, stderr)
}
