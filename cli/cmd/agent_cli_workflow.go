package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// workflow 域子命令：目录查询 / 草稿创建 / typed patch 校验与应用 / dry-run / 发布 / 历史提案查询。
// 全部打 /local/api/agent/workflows 网关（设计 5.6）；L2 发布与 L3 治理动作的
// 退出码 12/13 由网关 action_status 映射，本文件只拼参数与转发 JSON。

const agentCLIWorkflowUsage = `usage:
  mindfs workflow list
  mindfs workflow get <id>
  mindfs workflow available [--input <text>]
  mindfs workflow create <id> --file <path|-> [--author <A>]
  mindfs workflow replace <id> --file <path|-> --revision <R> [--author <A>]
  mindfs workflow patch-validate <id> --file <path|->
  mindfs workflow patch-apply <id> --file <path|->
  mindfs workflow dry-run --file <path|->
  mindfs workflow publish <id> [--scope project|global] [--revision <R>] [--by <who>]
  mindfs workflow proposals <id>   # 只读历史提案

replace 是整图替换（CAS：--revision 必须是 workflow get 返回的当前 rN），
适合 patch 写不出来时使用；它仍走 authoring 校验，不会绕过。
--file - 表示从标准输入读 JSON；--reason 为可选审计 / 升级上下文（worker 已免审批，无需 --confirm）。`

// workflowStdin 让测试注入 --file - 的标准输入；默认接 os.Stdin。
var workflowStdin io.Reader = os.Stdin

type workflowCLIFlags struct {
	root     string
	node     string
	file     string
	input    string
	author   string
	scope    string
	revision string
	by       string
	reason   string
	confirm  bool
}

func agentCLIWorkflow(args []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, agentCLIWorkflowUsage)
		return exitUsage
	}
	sub, rest := args[0], args[1:]
	if sub == "--help" || sub == "-h" || sub == "help" {
		_, _ = fmt.Fprint(stdout, agentCLIWorkflowUsage)
		return exitOK
	}
	f, positional, err := parseWorkflowFlags(rest)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	root := firstNonEmpty(f.root, client.root)
	node := firstNonEmpty(f.node, client.node)
	applyKanbanGovernance(client, f.confirm, f.reason)

	switch sub {
	case "list":
		return kanbanRequest(client, http.MethodGet, sessionGatewayPath("workflows", "", node), nil, false, stdout, stderr)
	case "get":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIWorkflowUsage)
		}
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("workflows", positional[0], node), rootQuery(root)), nil, false, stdout, stderr)
	case "available":
		q := rootQuery(root)
		setQuery(q, "user_input", f.input)
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("workflows", "available", node), q), nil, false, stdout, stderr)
	case "proposals":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIWorkflowUsage)
		}
		return kanbanRequest(client, http.MethodGet, withQuery(sessionGatewayPath("workflows", positional[0]+"/publish-proposals", node), rootQuery(root)), nil, false, stdout, stderr)
	case "create":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIWorkflowUsage)
		}
		graph, err := readWorkflowJSON(f.file)
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		body := map[string]any{"workflow_id": positional[0], "graph": graph}
		setQueryBody(body, "root_id", root)
		setQueryBody(body, "author", f.author)
		return kanbanRequest(client, http.MethodPost, sessionGatewayPath("workflows", "", node), body, false, stdout, stderr)
	case "replace":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIWorkflowUsage)
		}
		if strings.TrimSpace(f.revision) == "" {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("--revision is required for replace (current draft revision from `mindfs workflow get <id>`)")})
		}
		graph, err := readWorkflowJSON(f.file)
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		body := map[string]any{"base_revision": f.revision, "graph": graph}
		setQueryBody(body, "author", f.author)
		return kanbanRequest(client, http.MethodPut, sessionGatewayPath("workflows", positional[0], node), body, false, stdout, stderr)
	case "patch-validate", "patch-apply":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIWorkflowUsage)
		}
		patch, err := readWorkflowJSON(f.file)
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		suffix := "patch/validate"
		method := http.MethodPost
		if sub == "patch-apply" {
			suffix = "patch/apply"
		}
		return kanbanRequest(client, method, sessionGatewayPath("workflows", positional[0]+"/"+suffix, node), patch, false, stdout, stderr)
	case "dry-run":
		input, err := readWorkflowJSON(f.file)
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		// The endpoint takes {"graph":...}; a bare graph file is the common
		// authoring input, so wrap it unless the caller already sent an envelope.
		var obj map[string]json.RawMessage
		if json.Unmarshal(input, &obj) == nil {
			if _, ok := obj["graph"]; !ok {
				input = json.RawMessage(`{"graph":` + string(input) + `}`)
			}
		}
		return kanbanRequest(client, http.MethodPost, sessionGatewayPath("workflows", "dry-run", node), input, false, stdout, stderr)
	case "publish":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIWorkflowUsage)
		}
		if f.scope != "" && f.scope != "project" && f.scope != "global" {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("--scope must be project or global, got %q", f.scope)})
		}
		body := map[string]any{}
		setQueryBody(body, "confirmed_revision", f.revision)
		setQueryBody(body, "published_by", f.by)
		setQueryBody(body, "scope", f.scope)
		return kanbanRequest(client, http.MethodPost, sessionGatewayPath("workflows", positional[0]+"/publish", node), body, false, stdout, stderr)
	default:
		return usageErr(stderr, agentCLIWorkflowUsage)
	}
}

func parseWorkflowFlags(args []string) (*workflowCLIFlags, []string, error) {
	f := &workflowCLIFlags{}
	positional, err := parseKanbanArgs(args, agentCLIWorkflowUsage,
		map[string]*string{
			"--root": &f.root, "--node": &f.node, "--file": &f.file,
			"--input": &f.input, "--author": &f.author,
			"--scope": &f.scope, "--revision": &f.revision, "--by": &f.by,
			"--reason": &f.reason,
		},
		map[string]*bool{"--confirm": &f.confirm})
	if err != nil {
		return nil, nil, err
	}
	return f, positional, nil
}

// readWorkflowJSON 读 --file 指向的 JSON（"-" 读 stdin），并保证是合法 JSON。
func readWorkflowJSON(path string) (json.RawMessage, error) {
	if path == "" {
		return nil, &agentUsageError{err: fmt.Errorf("--file is required (use --file - for stdin)\n%s", agentCLIWorkflowUsage)}
	}
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(workflowStdin, 8<<20))
	} else {
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, &agentUsageError{err: fmt.Errorf("read %s: %w", path, err)}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return nil, &agentUsageError{err: fmt.Errorf("%s does not contain valid JSON", path)}
	}
	return json.RawMessage(trimmed), nil
}
