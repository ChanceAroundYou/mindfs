package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"mindfs/internal/mcpserver"
)

// mcpToolset 把 CLI 已有的 task / workflow 网关调用暴露成 MCP 工具。
// 只覆盖 worker 侧「看板任务 + workflow 触发/查看」的最小集合；治理/用户专属动作
// （publish / delete；pause/resume 已退役）留给 CLI/UI，不从 MCP 暴露，避免绕过治理语义。
type mcpToolset struct {
	client *agentCLIClient
	root   string
	node   string
}

func newMCPToolset(client *agentCLIClient, root, node string) *mcpToolset {
	return &mcpToolset{client: client, root: strings.TrimSpace(root), node: strings.TrimSpace(node)}
}

func (m *mcpToolset) tools() []mcpserver.Tool {
	return []mcpserver.Tool{
		m.archiveTool("task_archive", "归档已完成或已取消的任务，同时标记相关会话，不删除记录。", true),
		m.archiveTool("task_unarchive", "取消任务归档，不恢复执行或解除会话归档。", false),
		{
			Name:        "task_create",
			Description: "在看板上创建一个任务；默认在当前节点的默认项目里执行。input 是用户留言正文。worker 上可直接用本地草稿 workflow 启动：workflow=\"specified\" + workflow_version_id=\"<id>:draft-rN\"（草稿存于 worker 的 workflows.local.json，无需先发布）；发布仍走 CLI，MCP 不提供 publish。",
			InputSchema: mcpSchema([]string{"input"}, map[string]any{
				"input":               mcpString("用户留言 / 任务描述"),
				"name":                mcpString("任务显示名，可选"),
				"workflow":            mcpString("workflow 选择：empty|specified|disabled，或版本引用 <id>:draft-rN / <id>:vN（自动补 specified）；不填由 Router 决定"),
				"workflow_version_id": mcpString("workflow 版本引用 <id>:draft-rN / <id>:vN；workflow=specified 时指定"),
				"worktree":            map[string]any{"type": "boolean", "description": "是否用独立 worktree 执行"},
				"root_id":             mcpString("项目根路径，可选，默认取 CLI 配置"),
				"node":                mcpString("目标节点，可选"),
			}),
			Call: m.taskCreate,
		},
		{
			Name:        "task_list",
			Description: "列出看板任务，可按状态、归档状态与数量过滤。默认含已归档（archived=all）；archived=only 只列已归档，exclude 排除已归档；用 task_archive / task_unarchive 管理归档。",
			InputSchema: mcpSchema(nil, map[string]any{
				"status":      mcpString("状态过滤，如 pending / running / success / cancelled"),
				"archived":    mcpString("归档过滤：all（默认，含已归档）/ only（仅已归档）/ exclude（排除已归档）"),
				"limit":       mcpString("返回条数上限"),
				"task_number": mcpString("按任务编号精确过滤"),
				"root_id":     mcpString("项目根路径，可选"),
				"node":        mcpString("目标节点，可选"),
			}),
			Call: m.taskList,
		},
		{
			Name:        "task_get",
			Description: "查看单个任务的详情（状态、最近活动与事件）。",
			InputSchema: mcpSchema([]string{"task_id"}, map[string]any{
				"task_id": mcpString("任务 ID"),
				"root_id": mcpString("项目根路径，可选"),
				"node":    mcpString("目标节点，可选"),
			}),
			Call: m.taskGet,
		},
		{
			Name:        "task_message",
			Description: "向任务追加一条用户留言，触发下一轮 Router 决策。",
			InputSchema: mcpSchema([]string{"task_id", "body"}, map[string]any{
				"task_id":             mcpString("任务 ID"),
				"body":                mcpString("留言正文"),
				"agent":               mcpString("指定 agent，可选"),
				"workflow":            mcpString("workflow 选择：empty|specified|disabled，或版本引用 <id>:draft-rN / <id>:vN（自动补 specified）"),
				"workflow_version_id": mcpString("workflow 版本引用 <id>:draft-rN / <id>:vN；workflow=specified 时指定"),
				"root_id":             mcpString("项目根路径，可选"),
				"node":                mcpString("目标节点，可选"),
			}),
			Call: m.taskMessage,
		},
		{
			Name:        "task_cancel",
			Description: "取消一个任务：任务收成终态 cancelled（卡片落「已结束」），不再可继续；终态恢复由用户在 UI/CLI 执行。Router 不能自行取消任务、只能建议。worker 直接放行（审计留痕），不需要审批；chat 取消运行中的任务属高风险 L3，可能返回 pending_approval 审批卡。reason 是可选的取消原因/审计上下文，不必填。",
			InputSchema: mcpSchema([]string{"task_id"}, map[string]any{
				"task_id": mcpString("任务 ID"),
				"reason":  mcpString("取消原因，可选"),
				"root_id": mcpString("项目根路径，可选"),
				"node":    mcpString("目标节点，可选"),
			}),
			Call: m.taskCancel,
		},
		{
			Name:        "workflow_list",
			Description: "列出可用的 workflow 定义。worker 上包含本机草稿（workflows.local.json），草稿版本形如 <id>:draft-rN，可直接被 task_create/task_message 以 specified 引用。",
			InputSchema: mcpSchema(nil, map[string]any{
				"node": mcpString("目标节点，可选"),
			}),
			Call: m.workflowList,
		},
		{
			Name:        "workflow_get",
			Description: "查看单个 workflow 的图与版本信息。worker 本地草稿从 workflows.local.json 读取；发布只在 CLI：worker 直接放行，chat 的 global/覆盖发布走审批卡；普通 CLI 的 global/覆盖发布须验证主账户身份，与是否使用终端无关。",
			InputSchema: mcpSchema([]string{"workflow_id"}, map[string]any{
				"workflow_id": mcpString("workflow ID"),
				"root_id":     mcpString("项目根路径，可选"),
				"node":        mcpString("目标节点，可选"),
			}),
			Call: m.workflowGet,
		},
		{
			Name:        "workflow_available",
			Description: "按用户输入查询可触发的 workflow 建议（只读）。",
			InputSchema: mcpSchema([]string{"input"}, map[string]any{
				"input":   mcpString("用户输入 / 意图描述"),
				"root_id": mcpString("项目根路径，可选"),
				"node":    mcpString("目标节点，可选"),
			}),
			Call: m.workflowAvailable,
		},
		{
			Name:        "dispatch",
			Description: "用显式模型执行一次性分发，走与 `mindfs dispatch` 相同的 fail-closed 校验（harness、模型清单、预检、凭据）。harness 支持 claude / codex（清单按 agent 取，没有合并清单）。指定 node 时由本机守护进程跨节点执行，目标节点的预检与回执为准；不指定时在本节点执行。返回回执 JSON，其中 exit_code 0 表示成功，3=未知 harness，4=模型不在清单，5=预检失败，6=harness 未接受显式模型，7=目标节点不可达，8=目标节点不兼容。网关把别名改写成别的上游模型时记为 gateway_alias，不算失败。",
			InputSchema: mcpSchema([]string{"harness", "model", "prompt"}, map[string]any{
				"harness": mcpString("执行 agent：claude / codex"),
				"model":   mcpString("显式模型 ID，必须在该 harness 的清单里"),
				"prompt":  mcpString("一次性提示词正文"),
				"root_id": mcpString("项目根路径，可选，默认取 CLI 配置"),
				"timeout": mcpString("超时，Go duration 格式（如 2m），默认 10m"),
				"node":    mcpString("目标节点，可选；不填或 local 表示本节点"),
			}),
			Call: m.dispatchOnce,
		},
		{
			Name:        "session_list",
			Description: "列出本 root 的会话（key、标题、最近活动）。可选 node 过滤目标节点。",
			InputSchema: mcpSchema(nil, map[string]any{
				"node": mcpString("目标节点，可选；不填或 local 表示本节点"),
			}),
			Call: m.sessionList,
		},
		{
			Name:        "session_get",
			Description: "查看一个会话的详情。",
			InputSchema: mcpSchema([]string{"session_id"}, map[string]any{
				"session_id": mcpString("会话 key"),
				"node":       mcpString("目标节点，可选；不填或 local 表示本节点"),
			}),
			Call: m.sessionGet,
		},
		{
			Name:        "session_send",
			Description: "向一个会话留言（异步投递，不等待回复）。",
			InputSchema: mcpSchema([]string{"session_id", "message"}, map[string]any{
				"session_id": mcpString("会话 key"),
				"message":    mcpString("留言内容"),
				"node":       mcpString("目标节点，可选；不填或 local 表示本节点"),
			}),
			Call: m.sessionSend,
		},
		{
			Name:        "schedule_list",
			Description: "列出定时任务。",
			InputSchema: mcpSchema(nil, map[string]any{
				"node": mcpString("目标节点，可选；不填或 local 表示本节点"),
			}),
			Call: m.scheduleList,
		},
		{
			Name:        "schedule_run",
			Description: "立即运行一个定时任务。",
			InputSchema: mcpSchema([]string{"schedule_id"}, map[string]any{
				"schedule_id": mcpString("定时任务 id"),
				"node":        mcpString("目标节点，可选；不填或 local 表示本节点"),
			}),
			Call: m.scheduleRun,
		},
		{
			Name:        "node_list",
			Description: "列出节点表（在线态与角色）。",
			InputSchema: mcpSchema(nil, nil),
			Call:        m.nodeList,
		},
		{
			Name:        "root_list",
			Description: "列出项目根登记。可选 node 过滤。",
			InputSchema: mcpSchema(nil, map[string]any{
				"node": mcpString("目标节点，可选；不填或 local 表示本节点"),
			}),
			Call: m.rootList,
		},
	}
}

func (m *mcpToolset) taskCreate(ctx context.Context, args map[string]any) (any, error) {
	input, err := mcpRequired(args, "input")
	if err != nil {
		return nil, err
	}
	choice, versionID, err := normalizeWorkflowSelection(argString(args, "workflow"), argString(args, "workflow_version_id"))
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	body := map[string]any{"input": input}
	setQueryBody(body, "root_id", root)
	setQueryBody(body, "name", argString(args, "name"))
	setQueryBody(body, "workflow_choice", choice)
	setQueryBody(body, "workflow_version_id", versionID)
	if argBool(args, "worktree") {
		body["create_worktree"] = true
	}
	return m.call(ctx, http.MethodPost, withQuery(sessionGatewayPath("tasks", "", node), rootQuery(root)), body)
}

func (m *mcpToolset) taskList(ctx context.Context, args map[string]any) (any, error) {
	root, node := m.scope(args)
	q := rootQuery(root)
	setQuery(q, "status", argString(args, "status"))
	setQuery(q, "archived", argString(args, "archived"))
	setQuery(q, "limit", argString(args, "limit"))
	setQuery(q, "task_number", argString(args, "task_number"))
	return m.call(ctx, http.MethodGet, withQuery(sessionGatewayPath("tasks", "", node), q), nil)
}

func (m *mcpToolset) taskGet(ctx context.Context, args map[string]any) (any, error) {
	id, err := mcpRequired(args, "task_id")
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	return m.call(ctx, http.MethodGet, withQuery(sessionGatewayPath("tasks", url.PathEscape(id), node), rootQuery(root)), nil)
}

func (m *mcpToolset) taskMessage(ctx context.Context, args map[string]any) (any, error) {
	id, err := mcpRequired(args, "task_id")
	if err != nil {
		return nil, err
	}
	text, err := mcpRequired(args, "body")
	if err != nil {
		return nil, err
	}
	choice, versionID, err := normalizeWorkflowSelection(argString(args, "workflow"), argString(args, "workflow_version_id"))
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	body := map[string]any{"body": text}
	setQueryBody(body, "root_id", root)
	setQueryBody(body, "agent", argString(args, "agent"))
	setQueryBody(body, "workflow_choice", choice)
	setQueryBody(body, "workflow_version_id", versionID)
	return m.call(ctx, http.MethodPost, sessionGatewayPath("tasks", url.PathEscape(id)+"/messages", node), body)
}

func (m *mcpToolset) taskCancel(ctx context.Context, args map[string]any) (any, error) {
	id, err := mcpRequired(args, "task_id")
	if err != nil {
		return nil, err
	}
	reason := argString(args, "reason")
	root, node := m.scope(args)
	q := url.Values{}
	setQuery(q, "reason", reason)
	body := map[string]any{}
	setQueryBody(body, "reason", reason)
	setQueryBody(body, "root_id", root)
	return m.call(ctx, http.MethodPost, withQuery(sessionGatewayPath("tasks", url.PathEscape(id)+"/cancel", node), q), body)
}

func (m *mcpToolset) workflowList(ctx context.Context, args map[string]any) (any, error) {
	_, node := m.scope(args)
	return m.call(ctx, http.MethodGet, sessionGatewayPath("workflows", "", node), nil)
}

func (m *mcpToolset) workflowGet(ctx context.Context, args map[string]any) (any, error) {
	id, err := mcpRequired(args, "workflow_id")
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	return m.call(ctx, http.MethodGet, withQuery(sessionGatewayPath("workflows", url.PathEscape(id), node), rootQuery(root)), nil)
}

func (m *mcpToolset) workflowAvailable(ctx context.Context, args map[string]any) (any, error) {
	input, err := mcpRequired(args, "input")
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	q := rootQuery(root)
	setQuery(q, "user_input", input)
	return m.call(ctx, http.MethodGet, withQuery(sessionGatewayPath("workflows", "available", node), q), nil)
}

func (m *mcpToolset) dispatchOnce(ctx context.Context, args map[string]any) (any, error) {
	harness, err := mcpRequired(args, "harness")
	if err != nil {
		return nil, err
	}
	model, err := mcpRequired(args, "model")
	if err != nil {
		return nil, err
	}
	prompt, _ := args["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("missing required argument %q", "prompt")
	}
	root, node := m.scope(args)
	timeout := strings.TrimSpace(argString(args, "timeout"))
	node = strings.TrimSpace(node)
	if node != "" && !strings.EqualFold(node, "local") {
		return m.dispatchRemoteOnce(ctx, node, harness, model, prompt, root, timeout, "")
	}
	// Dispatch always runs on this node's daemon: the harness binary and
	// credentials are local. The daemon's Turn engine owns execution, so the
	// CLI process no longer runs the harness itself.
	workDir, _ := os.Getwd()
	return m.dispatchRemoteOnce(ctx, "local", harness, model, prompt, root, timeout, workDir)
}

// dispatchRemoteOnce hands the request to this node's daemon, which owns the
// node table and link token. The target verdict is returned verbatim.
func (m *mcpToolset) dispatchRemoteOnce(ctx context.Context, node, harness, model, prompt, root, timeout, workDir string) (any, error) {
	body := map[string]any{
		"harness": harness,
		"model":   model,
		"prompt":  prompt,
	}
	if root != "" {
		body["root_id"] = root
	}
	if timeout != "" {
		body["timeout"] = timeout
	}
	if strings.TrimSpace(workDir) != "" {
		body["work_dir"] = workDir
	}
	receipt, err := dispatchSubmitAndPoll(ctx, m.client, strings.TrimSpace(node), body,
		dispatchPollBudget(dispatchTimeoutValue(timeout)))
	if err != nil {
		return nil, err
	}
	return receipt, nil
}

func (m *mcpToolset) scope(args map[string]any) (root, node string) {
	root = strings.TrimSpace(argString(args, "root_id"))
	if root == "" {
		root = m.root
	}
	node = strings.TrimSpace(argString(args, "node"))
	if node == "" {
		node = m.node
	}
	return root, node
}

func (m *mcpToolset) call(ctx context.Context, method, path string, body any) (any, error) {
	var out map[string]any
	if _, err := m.client.Do(ctx, method, path, body, &out); err != nil {
		// 治理结果（pending_approval 等）的完整响应体里带 approval_id，
		// 直接交给模型，别压成一句 message。
		var gw *agentGatewayError
		if errors.As(err, &gw) && len(gw.Body) > 0 {
			return nil, fmt.Errorf("%s", strings.TrimSpace(string(gw.Body)))
		}
		return nil, err
	}
	if out == nil {
		out = map[string]any{"ok": true}
	}
	return out, nil
}

// agentCLIMCP 是 `mindfs mcp` 的入口：stdio MCP 服务，stdout 只走协议消息。
func agentCLIMCP(client *agentCLIClient) int {
	srv := &mcpserver.Server{
		Name:    "mindfs",
		Version: version,
		Tools:   newMCPToolset(client, client.root, client.node).tools(),
	}
	if err := srv.Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mindfs mcp:", err)
		return exitRuntime
	}
	return exitOK
}

func mcpString(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func mcpSchema(required []string, props map[string]any) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func mcpRequired(args map[string]any, key string) (string, error) {
	if v := strings.TrimSpace(argString(args, key)); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("missing required argument %q", key)
}

func argString(args map[string]any, key string) string {
	switch v := args[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		return ""
	}
}

func argBool(args map[string]any, key string) bool {
	switch v := args[key].(type) {
	case bool:
		return v
	case string:
		parsed, _ := strconv.ParseBool(strings.TrimSpace(v))
		return parsed
	default:
		return false
	}
}

// session / schedule / node / root 工具是网关端点的薄映射，镜像各自 CLI 子命令
// 打的确切 path/method/body（session_send 与 `mindfs session send` 同端点同 body）。

func (m *mcpToolset) sessionList(ctx context.Context, args map[string]any) (any, error) {
	root, node := m.scope(args)
	return m.call(ctx, http.MethodGet, withQuery(sessionGatewayPath("sessions", "", node), rootQuery(root)), nil)
}

func (m *mcpToolset) sessionGet(ctx context.Context, args map[string]any) (any, error) {
	sessionID, err := mcpRequired(args, "session_id")
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	return m.call(ctx, http.MethodGet, withQuery(sessionGatewayPath("sessions", sessionID, node), rootQuery(root)), nil)
}

func (m *mcpToolset) sessionSend(ctx context.Context, args map[string]any) (any, error) {
	sessionID, err := mcpRequired(args, "session_id")
	if err != nil {
		return nil, err
	}
	message, err := mcpRequired(args, "message")
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	body := map[string]any{
		"root_id": root,
		"message": message,
		"sender":  map[string]any{"reply_mode": "async"},
	}
	return m.call(ctx, http.MethodPost, withQuery(sessionGatewayPath("sessions", sessionID+"/messages", node), rootQuery(root)), body)
}

func (m *mcpToolset) scheduleList(ctx context.Context, args map[string]any) (any, error) {
	root, node := m.scope(args)
	return m.call(ctx, http.MethodGet, withQuery(sessionGatewayPath("schedules", "", node), rootQuery(root)), nil)
}

func (m *mcpToolset) scheduleRun(ctx context.Context, args map[string]any) (any, error) {
	scheduleID, err := mcpRequired(args, "schedule_id")
	if err != nil {
		return nil, err
	}
	root, node := m.scope(args)
	return m.call(ctx, http.MethodPost, withQuery(sessionGatewayPath("schedules", scheduleID+"/run", node), rootQuery(root)), nil)
}

func (m *mcpToolset) nodeList(ctx context.Context, args map[string]any) (any, error) {
	return m.call(ctx, http.MethodGet, "/local/api/agent/nodes", nil)
}

func (m *mcpToolset) rootList(ctx context.Context, args map[string]any) (any, error) {
	path := "/local/api/agent/roots"
	if node := strings.TrimSpace(argString(args, "node")); node != "" && node != "local" {
		path += "?node=" + url.QueryEscape(node)
	}
	return m.call(ctx, http.MethodGet, path, nil)
}
