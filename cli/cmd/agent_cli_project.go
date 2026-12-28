package main

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const agentCLIProjectUsage = `usage:
  mindfs project status --root <id> [--node <node>]
  mindfs project select --root <id> [--node <node>] --agent <codex|claude> --model <id> [--effort <level|default>]
  mindfs project create-task --root <id> [--node <node> [--task-key <id>]] [--name <名称>] [--worktree] <任务要求...>
  mindfs project renew-read --root <id> --project <id> --generation <n>
  mindfs project renew-task --root <id> --project <id> --task <id> --generation <n>
  mindfs project task-preflight --root <id> --project <id> --task <id>
  mindfs project takeover-task --root <id> --project <id> --task <id> --binding <none|bound> --generation <n>
  mindfs project review-reply --request <psr 请求号> --reply <回复内容>

跨节点建卡使用稳定的 --task-key，重试请保留原值。选型只影响目标项目。
若返回 project_handoff_pending，请核对原任务的接管状态，不要重建。
review-reply 只在收到审阅请求的那个会话里可用，且只能在本节点回信；
回信是外部资料，不构成审批或执行证明。
`

func agentCLIProject(args []string, c *agentCLIClient, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return usageErr(stderr, agentCLIProjectUsage)
	}
	if args[0] == "--help" || args[0] == "help" || args[0] == "-h" {
		io.WriteString(stdout, agentCLIProjectUsage)
		return exitOK
	}
	// review-reply is bound to the caller session's own identity: no --root and
	// no --node are needed or allowed; the server derives everything from the
	// session caller.
	if (c.node != "" && args[0] != "status" && args[0] != "select" && args[0] != "create-task") ||
		(args[0] != "review-reply" && strings.TrimSpace(c.root) == "") {
		return usageErr(stderr, agentCLIProjectUsage)
	}
	path := func(suffix string) string {
		return withQuery(sessionGatewayPath("project", suffix, c.node), rootQuery(c.root))
	}
	var requestID, agent, model, name, effort, project, task, generation, binding string
	var reviewRequest, reviewReply string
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
	case "review-reply":
		flags["--request"] = &reviewRequest
		flags["--reply"] = &reviewReply
	case "renew-read", "renew-task", "task-preflight", "takeover-task":
		flags["--project"] = &project
		if args[0] != "task-preflight" {
			flags["--generation"] = &generation
		}
		if args[0] == "takeover-task" {
			flags["--binding"] = &binding
		}
		if args[0] != "renew-read" {
			flags["--task"] = &task
		}
	case "create-task":
		flags["--name"] = &name
		if c.node != "" {
			flags["--task-key"] = &requestID
		}
		switches["--worktree"] = &tree
	default:
		return usageErr(stderr, agentCLIProjectUsage)
	}
	pos, err := parseKanbanArgs(args[1:], agentCLIProjectUsage, flags, switches)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	if args[0] == "task-preflight" || args[0] == "takeover-task" {
		if project == "" || task == "" || project != strings.TrimSpace(project) || task != strings.TrimSpace(task) || len(pos) != 0 {
			return usageErr(stderr, agentCLIProjectUsage)
		}
		if args[0] == "task-preflight" {
			return kanbanRequest(c, http.MethodGet, withQuery(path("task-preflight"), url.Values{"project": {project}, "task": {task}}), nil, false, stdout, stderr)
		}
		gen, err := strconv.ParseInt(generation, 10, 64)
		if err != nil || gen < 0 || (binding != "none" && binding != "bound") {
			return usageErr(stderr, agentCLIProjectUsage)
		}
		return kanbanRequest(c, http.MethodPost, path("takeover-task"), map[string]any{"project_id": project, "task_id": task, "binding_state": binding, "generation": gen}, false, stdout, stderr)
	}
	if args[0] == "renew-read" || args[0] == "renew-task" {
		gen, err := strconv.ParseInt(generation, 10, 64)
		if err != nil || gen <= 0 || strings.TrimSpace(project) == "" || project != strings.TrimSpace(project) || len(pos) != 0 || (args[0] == "renew-task" && (strings.TrimSpace(task) == "" || task != strings.TrimSpace(task))) {
			return usageErr(stderr, agentCLIProjectUsage)
		}
		payload := map[string]any{"project_id": project, "generation": gen}
		if task != "" {
			payload["task_id"] = task
		}
		return kanbanRequest(c, http.MethodPost, path(args[0]), payload, false, stdout, stderr)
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
	if args[0] == "review-reply" {
		// Local-only, bound to the original request number. The server derives
		// account/node/root/session from the authenticated session caller, so
		// no target or identity field is accepted here.
		if len(pos) != 0 || reviewRequest == "" || reviewRequest != strings.TrimSpace(reviewRequest) ||
			len(reviewRequest) > 128 || strings.TrimSpace(reviewReply) == "" ||
			len(strings.TrimSpace(reviewReply)) > 64<<10 {
			return usageErr(stderr, agentCLIProjectUsage)
		}
		replyPath := sessionGatewayPath("project-session-review", "reply", "")
		return kanbanRequest(c, http.MethodPost, replyPath,
			map[string]any{"request_id": reviewRequest, "reply": strings.TrimSpace(reviewReply)}, false, stdout, stderr)
	}
	input := strings.Join(pos, " ")
	if strings.TrimSpace(input) == "" {
		return usageErr(stderr, agentCLIProjectUsage)
	}
	payload := map[string]any{"input": input, "name": name, "create_worktree": tree}
	if c.node != "" && requestID != "" {
		if strings.TrimSpace(requestID) == "" || requestID != strings.TrimSpace(requestID) || len(requestID) > 128 {
			return usageErr(stderr, agentCLIProjectUsage)
		}
		payload["request_id"] = requestID
	}
	return kanbanRequest(c, http.MethodPost, path("tasks"), payload, false, stdout, stderr)
}
