package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// task 域子命令：看板任务的查询 / 留言 / 推进 / 排障 / escalate。
// 全部是 /local/api/agent/tasks 网关的薄客户端；治理退出码 10/11/12/13
// 由网关 action_status 映射（设计 5.4），这里只负责拼参数与打指引。

const agentCLITaskUsage = `usage:
  mindfs task list [--status <状态>] [--archived <all|only|exclude>] [--limit <N>] [--task-number <N>]
  mindfs task get <id|#N> [--task-number <N>]
  mindfs task runs <id>
  mindfs task overview
  mindfs task create <输入...> [--name <N>] [--agent <A>] [--model <M>] [--effort <E>] [--defer] [--worktree] [--workflow-choice <C>] [--workflow-version-id <V>]
  mindfs task message <id|#N> <正文...> [--agent <A>] [--workflow-choice <C>] [--workflow-version-id <V>]
  mindfs task start|complete|cancel <id> [--reason <R>]
  mindfs task archive|unarchive <task_id> [--root <root>] [--node <node>]
  mindfs task delete <id>
  mindfs task decisions <id>
  mindfs task router-transcript <id>
  mindfs task escalate <id> --action <A> --reason <W> [--target <JSON>] [--params <JSON>]

普通建卡使用结构化选择，默认派给单个 Worker；显式项目任务由 mindfs project create-task 规划。
任务只有 4 个状态：pending / running / success / cancelled，没有 paused。
cancel 把任务收成终态 cancelled（已结束，不再可继续）；终态恢复由用户在 UI/CLI 执行。
取消任务由用户经 UI/CLI 执行；项目负责人可申请 terminated/superseded，须原卡批准且任务空闲。
提问与审批统一表现为 PendingAsk，在 UI 里回答，CLI 没有 gate 命令。
跨项目留言使用 task message '#编号' 正文 --node 节点 --root 项目，仅转交原卡所属项目负责人。
task message 按调用身份归因：用户消息触发 Router 决策；受管 Worker 的进度留言按项目事件/报告处理，可发到同项目其他任务，不要求原卡或 Run 编号。
创建响应可能含 wake_subscription（唤醒订阅状态）；创建/留言的受理结果不等同于送达或执行回执。检查任务和 Run 获取执行事实。root_id 指项目根，读操作支持跨节点。
取消运行中任务是高风险操作，可能进入审批；归档与取消归档仅标记终态任务，不改变执行状态。
任务归档：只有终态（success / cancelled）可归档，否则网关回 409；默认列表含已归档任务，
--archived only 只列已归档，exclude 排除已归档（工作台 overview 始终隐藏已归档）。
取消归档不恢复执行、不改终态、不解除相关会话归档。

终态任务归档和取消归档无需审批。受管 Agent 可带 caller token 跨节点操作；普通 CLI 跨节点需 --operator-stdin <主账户名>，从标准输入读取单行密码，不与 --caller-token 或 --addr 混用。
通用标志：--root / --node / --user / --json / --reason（审批按调用身份与操作风险判定）
--workflow-choice 取 empty|specified|disabled|<workflow-id>|<id>:draft-rN|<id>:vN（--workflow 为别名）；
--workflow <id> 由后端解析：最新发布版本，无发布版本时回落到本地草稿；
显式钉版本写 --workflow <id>:draft-rN 或 <id>:vN（自动补成 specified）。`

type taskCLIFlags struct {
	root              string
	node              string
	status            string
	archived          string
	limit             string
	taskNumber        string
	name              string
	workflow          string
	workflowVersionID string
	agent             string
	model, effort     string
	deferStart        bool
	action            string
	target            string
	params            string
	file              string
	reason            string
	confirm           bool
	worktree          bool
}

// parseKanbanArgs 是 task / workflow / schedule 三个域共用的标志解析器：
// 值标志（含 `--flag=value` 形式）与布尔标志之外的位置参数按顺序收集。
func parseKanbanArgs(args []string, usage string, valueFlags map[string]*string, boolFlags map[string]*bool) ([]string, error) {
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if target, val, ok := splitKanbanKV(arg, valueFlags); ok {
			*target = val
			continue
		}
		if target, ok := valueFlags[arg]; ok {
			if i+1 >= len(args) {
				return nil, &agentUsageError{err: fmt.Errorf("flag %s requires a value\n%s", arg, usage)}
			}
			i++
			*target = args[i]
			continue
		}
		if target, ok := boolFlags[arg]; ok {
			*target = true
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return nil, &agentUsageError{err: fmt.Errorf("unknown flag %q\n%s", arg, usage)}
		}
		positional = append(positional, arg)
	}
	return positional, nil
}

func splitKanbanKV(arg string, valueFlags map[string]*string) (*string, string, bool) {
	for key, target := range valueFlags {
		if strings.HasPrefix(arg, key+"=") {
			return target, arg[len(key)+1:], true
		}
	}
	return nil, "", false
}

// kanbanRequest 打一次网关请求：失败时先打治理指引再打错误行；
// 成功时打印紧凑 JSON（表格投影由后续任务提供）。
func kanbanRequest(client *agentCLIClient, method, path string, body any, quiet bool, stdout, stderr io.Writer) int {
	var out map[string]any
	if _, err := client.Do(context.Background(), method, path, body, &out); err != nil {
		printGovernanceHint(stderr, err)
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	if reason, _ := out["dispatch_error"].(string); reason != "" {
		fmt.Fprintln(stderr, "任务已保留，执行未确认，请核对原卡，勿重复建卡。", reason)
	}
	if pending, _ := out["project_handoff_pending"].(bool); pending {
		fmt.Fprintln(stderr, "项目接管尚未完成，请用原任务 ID 查询 Run 和执行节点，不要重复创建。")
	}
	if !quiet {
		printCLIOutput(stdout, false, out, nil)
	}
	return exitOK
}

func applyKanbanGovernance(client *agentCLIClient, confirm bool, reason string) {
	if confirm {
		client.confirm = true
	}
	if reason != "" {
		client.reason = reason
	}
}

func agentCLITask(args []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, agentCLITaskUsage)
		return exitUsage
	}
	sub, rest := args[0], args[1:]
	if sub == "--help" || sub == "-h" || sub == "help" {
		_, _ = fmt.Fprint(stdout, agentCLITaskUsage)
		return exitOK
	}
	f, positional, err := parseTaskFlags(rest)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	root := firstNonEmpty(f.root, client.root)
	node := firstNonEmpty(f.node, client.node)
	applyKanbanGovernance(client, f.confirm, f.reason)
	// 顶层分发会把子命令之后的 --reason 当全局剥离（client.reason），
	// 子命令这边必须回退读回，否则 escalate 的必填 reason 会退 2 usage。
	if f.reason == "" {
		f.reason = client.reason
	}

	switch sub {
	case "list":
		archived := strings.ToLower(strings.TrimSpace(f.archived))
		switch archived {
		case "", "all", "only", "exclude":
		default:
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("--archived must be all, only, or exclude: %s", f.archived)})
		}
		q := rootQuery(root)
		setQuery(q, "status", f.status)
		setQuery(q, "archived", archived)
		setQuery(q, "limit", f.limit)
		setQuery(q, "task_number", f.taskNumber)
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("tasks", "", node), q), nil, false, stdout, stderr)
	case "get":
		ref := ""
		switch {
		case len(positional) == 1:
			ref = positional[0]
		case len(positional) == 0 && strings.TrimSpace(f.taskNumber) != "":
			ref = "#" + strings.TrimPrefix(strings.TrimSpace(f.taskNumber), "#")
		default:
			return usageErr(stderr, agentCLITaskUsage)
		}
		if n, ok := taskNumberRef(ref); ok {
			detail, err := taskDetailByNumber(client, root, node, n)
			if err != nil {
				return agentCLIExitWithError(stderr, err)
			}
			printCLIOutput(stdout, false, detail, nil)
			return exitOK
		}
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("tasks", ref, node), rootQuery(root)), nil, false, stdout, stderr)
	case "runs":
		if len(positional) != 1 || strings.ContainsAny(positional[0], "/?#") {
			return usageErr(stderr, agentCLITaskUsage)
		}
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("tasks", positional[0]+"/runflow/nodes", node), rootQuery(root)), nil, false, stdout, stderr)
	case "overview":
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("tasks", "overview", node), rootQuery(root)), nil, false, stdout, stderr)
	case "create":
		if len(positional) == 0 {
			return usageErr(stderr, agentCLITaskUsage)
		}
		body, err := buildTaskCreateBody(strings.Join(positional, " "), root, taskCreateOptions{
			name: f.name, agent: f.agent, model: f.model, effort: f.effort,
			workflow: f.workflow, workflowVersion: f.workflowVersionID,
			deferStart: f.deferStart, worktree: f.worktree,
		})
		if err != nil {
			return agentCLIExitWithError(stderr, &agentUsageError{err: err})
		}
		return kanbanRequest(client, http.MethodPost, withQuery(sessionGatewayPath("tasks", "", node), rootQuery(root)), body, false, stdout, stderr)
	case "message":
		if len(positional) < 2 {
			return usageErr(stderr, agentCLITaskUsage)
		}
		body := map[string]any{"root_id": root, "body": strings.Join(positional[1:], " ")}
		choice, versionID, err := normalizeWorkflowSelection(f.workflow, f.workflowVersionID)
		if err != nil {
			return agentCLIExitWithError(stderr, &agentUsageError{err: err})
		}
		setQueryBody(body, "agent", f.agent)
		setQueryBody(body, "workflow_choice", choice)
		setQueryBody(body, "workflow_version_id", versionID)
		id := positional[0]
		if n, ok := taskNumberRef(id); ok {
			id, err = taskIDByNumber(client, root, node, n)
			if err != nil {
				return agentCLIExitWithError(stderr, err)
			}
		}
		if !validMessageTaskID(id) {
			return usageErr(stderr, agentCLITaskUsage)
		}
		return kanbanRequest(client, http.MethodPost, sessionGatewayPath("tasks", id+"/messages", node), body, false, stdout, stderr)
	case "archive", "unarchive":
		if len(positional) != 1 || strings.TrimSpace(positional[0]) == "" || strings.ContainsAny(positional[0], "/\\?#%") || positional[0] == "." || positional[0] == ".." {
			return usageErr(stderr, agentCLITaskUsage)
		}
		body := map[string]any{"archived": sub == "archive"}
		setQueryBody(body, "root_id", root)
		return kanbanRequest(client, http.MethodPost, sessionGatewayPath("tasks", positional[0]+"/archive", node), body, false, stdout, stderr)
	case "start", "complete", "cancel":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLITaskUsage)
		}
		body := map[string]any{}
		setQueryBody(body, "root_id", root)
		setQueryBody(body, "reason", f.reason)
		return kanbanRequest(client, http.MethodPost, sessionGatewayPath("tasks", positional[0]+"/"+sub, node), body, false, stdout, stderr)
	case "delete":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLITaskUsage)
		}
		return kanbanRequest(client, http.MethodDelete, withQuery(sessionGatewayPath("tasks", positional[0], node), rootQuery(root)), nil, false, stdout, stderr)
	case "decisions":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLITaskUsage)
		}
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("tasks", positional[0]+"/router-decisions", node), rootQuery(root)), nil, false, stdout, stderr)
	case "router-transcript":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLITaskUsage)
		}
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("tasks", positional[0]+"/router-session/transcript", node), rootQuery(root)), nil, false, stdout, stderr)
	case "escalate":
		return taskEscalate(client, positional, f, node, stdout, stderr)
	default:
		return usageErr(stderr, agentCLITaskUsage)
	}
}

// taskEscalate 是 worker 的唯一升级出口：fire-and-yield（设计 5.3）。
// 网关 202 escalated → 退 11，指引由 printGovernanceHint 打出。
func taskEscalate(client *agentCLIClient, positional []string, f *taskCLIFlags, node string, stdout, stderr io.Writer) int {
	if len(positional) != 1 || f.action == "" || f.reason == "" {
		return usageErr(stderr, agentCLITaskUsage)
	}
	body := map[string]any{"action": f.action, "reason": f.reason}
	if f.target != "" {
		target, ok := parseJSONObjectFlag(f.target, "--target")
		if !ok {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("--target must be a JSON object: %s", f.target)})
		}
		body["target"] = target
	}
	if f.params != "" {
		params, ok := parseJSONObjectFlag(f.params, "--params")
		if !ok {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("--params must be a JSON object: %s", f.params)})
		}
		body["params"] = params
	}
	if root := firstNonEmpty(f.root, client.root); root != "" {
		body["root_id"] = root
	}
	return kanbanRequest(client, http.MethodPost, sessionGatewayPath("tasks", positional[0]+"/escalate", node), body, false, stdout, stderr)
}

func parseTaskFlags(args []string) (*taskCLIFlags, []string, error) {
	f := &taskCLIFlags{}
	positional, err := parseKanbanArgs(args, agentCLITaskUsage,
		map[string]*string{
			"--root": &f.root, "--node": &f.node,
			"--status": &f.status, "--archived": &f.archived, "--limit": &f.limit, "--task-number": &f.taskNumber,
			"--name": &f.name, "--workflow": &f.workflow, "--workflow-choice": &f.workflow,
			"--workflow-version-id": &f.workflowVersionID,
			"--model":               &f.model, "--effort": &f.effort,
			"--agent": &f.agent, "--action": &f.action, "--target": &f.target, "--params": &f.params,
			"--file": &f.file, "--reason": &f.reason,
		},
		map[string]*bool{"--confirm": &f.confirm, "--worktree": &f.worktree, "--defer": &f.deferStart})
	if err != nil {
		return nil, nil, err
	}
	return f, positional, nil
}

// taskNumberRef 识别 "#N" 形式的任务编号引用。
func taskNumberRef(ref string) (int, bool) {
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, "#") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(ref, "#"))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// taskDetailByNumber 经 /local/api/agent/tasks 网关按编号取任务详情。
// 网关本地回放与 Web 看板相同的 /api/tasks handler，因此这是两端唯一的取数入口。
// 返回原始 detail，调用方可保留既有 JSON 输出格式。
func taskDetailByNumber(client *agentCLIClient, root, node string, n int) (json.RawMessage, error) {
	id, err := taskIDByNumber(client, root, node, n)
	if err != nil {
		return nil, err
	}
	var detail json.RawMessage
	_, err = client.Do(context.Background(), http.MethodGet, withQuery(sessionGatewayPath("tasks", id, node), rootQuery(root)), nil, &detail)
	return detail, err
}

func validMessageTaskID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "/\\?#%:") && id != "." && id != ".."
}

func taskIDByNumber(client *agentCLIClient, root, node string, n int) (string, error) {
	q := rootQuery(root)
	q.Set("task_number", strconv.Itoa(n))
	q.Set("limit", "1")
	var list struct {
		Items []struct {
			Task struct {
				ID     string `json:"id"`
				Number int    `json:"task_number"`
			} `json:"task"`
		} `json:"items"`
	}
	if _, err := client.Do(context.Background(), http.MethodGet, withQuery(sessionGatewayPath("tasks", "", node), q), nil, &list); err != nil {
		return "", err
	}
	if len(list.Items) != 1 || list.Items[0].Task.Number != n || !validMessageTaskID(list.Items[0].Task.ID) {
		return "", fmt.Errorf("task #%d not found or mismatched", n)
	}
	return list.Items[0].Task.ID, nil
}

func usageErr(stderr io.Writer, usage string) int {
	_, _ = fmt.Fprint(stderr, usage)
	return exitUsage
}

func parseJSONObjectFlag(raw, name string) (map[string]any, bool) {
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, false
	}
	return out, true
}

// normalizeWorkflowSelection maps the CLI surface onto the server enum.
// --workflow is a choice ("empty"/"specified"/"disabled") or a workflow
// reference: a bare id (resolved server-side to the latest published version,
// or to the local draft when nothing is published) or <id>:draft-rN / <id>:vN
// (pinning that exact version). An explicit --workflow-version-id wins over a
// bare id and must agree with a full reference.
func normalizeWorkflowSelection(workflow, versionID string) (string, string, error) {
	workflow = strings.TrimSpace(workflow)
	versionID = strings.TrimSpace(versionID)
	switch workflow {
	case "", "empty", "specified", "disabled":
		if workflow == "" && versionID != "" {
			return "specified", versionID, nil
		}
		return workflow, versionID, nil
	}
	if strings.Contains(workflow, ":") {
		if versionID != "" && versionID != workflow {
			return "", "", fmt.Errorf("--workflow-choice %q conflicts with --workflow-version-id %q", workflow, versionID)
		}
		return "specified", workflow, nil
	}
	if versionID != "" {
		return "specified", versionID, nil
	}
	return "specified", workflow, nil
}
