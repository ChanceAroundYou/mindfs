package main

import (
	"fmt"
	"io"
	"net/http"
)

// schedule 域子命令：定时任务的增删改查与立即运行。
// 全部打 /local/api/agent/schedules 网关；请求体字段对齐 scheduled.SaveInput
// （--cron 映射 task_cron），--node 透传路由到目标节点的 schedules service。

const agentCLIScheduleUsage = `usage:
  mindfs schedule list
  mindfs schedule create --name <N> --cron <EXPR> --agent <A> --prompt <P> [--model <M>] [--enabled]
  mindfs schedule update <id> [--name <N>] [--cron <EXPR>] [--agent <A>] [--prompt <P>] [--model <M>] [--enabled]
  mindfs schedule delete <id>
  mindfs schedule run <id>

--reason 为可选审计 / 升级上下文（worker 已免审批，无需 --confirm）；--root / --node / --user / --json 为全局标志。`

type scheduleCLIFlags struct {
	root    string
	node    string
	name    string
	cron    string
	agent   string
	prompt  string
	model   string
	enabled bool
	reason  string
	confirm bool
}

func agentCLISchedule(args []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, agentCLIScheduleUsage)
		return exitUsage
	}
	sub, rest := args[0], args[1:]
	if sub == "--help" || sub == "-h" || sub == "help" {
		_, _ = fmt.Fprint(stdout, agentCLIScheduleUsage)
		return exitOK
	}
	f, positional, err := parseScheduleFlags(rest)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	root := firstNonEmpty(f.root, client.root)
	node := firstNonEmpty(f.node, client.node)
	applyKanbanGovernance(client, f.confirm, f.reason)

	switch sub {
	case "list":
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("schedules", "", node), rootQuery(root)), nil, false, stdout, stderr)
	case "create", "update":
		if sub == "update" && len(positional) != 1 {
			return usageErr(stderr, agentCLIScheduleUsage)
		}
		if sub == "create" && (f.name == "" || f.cron == "" || f.agent == "" || f.prompt == "") {
			return usageErr(stderr, agentCLIScheduleUsage)
		}
		method := http.MethodPost
		path := sessionGatewayPath("schedules", "", node)
		if sub == "update" {
			method = http.MethodPut
			path = sessionGatewayPath("schedules", positional[0], node)
		}
		body := map[string]any{}
		setQueryBody(body, "root_id", root)
		setQueryBody(body, "name", f.name)
		setQueryBody(body, "task_cron", f.cron)
		setQueryBody(body, "agent", f.agent)
		setQueryBody(body, "prompt", f.prompt)
		setQueryBody(body, "model", f.model)
		if f.enabled {
			body["enabled"] = true
		}
		return kanbanRequest(client, method, withQuery(path, rootQuery(root)), body, false, stdout, stderr)
	case "delete", "run":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIScheduleUsage)
		}
		path := withQuery(sessionGatewayPath("schedules", positional[0], node), rootQuery(root))
		method := http.MethodDelete
		if sub == "run" {
			method = http.MethodPost
			path = withQuery(sessionGatewayPath("schedules", positional[0]+"/run", node), rootQuery(root))
		}
		return kanbanRequest(client, method, path, nil, false, stdout, stderr)
	default:
		return usageErr(stderr, agentCLIScheduleUsage)
	}
}

func parseScheduleFlags(args []string) (*scheduleCLIFlags, []string, error) {
	f := &scheduleCLIFlags{}
	positional, err := parseKanbanArgs(args, agentCLIScheduleUsage,
		map[string]*string{
			"--root": &f.root, "--node": &f.node, "--name": &f.name,
			"--cron": &f.cron, "--agent": &f.agent, "--prompt": &f.prompt,
			"--model": &f.model, "--reason": &f.reason,
		},
		map[string]*bool{"--enabled": &f.enabled, "--confirm": &f.confirm})
	if err != nil {
		return nil, nil, err
	}
	return f, positional, nil
}
