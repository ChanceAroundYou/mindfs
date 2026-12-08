package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// approval 子命令是薄客户端：全部打本机网关 /local/api/agent/approvals*。
// wait 用分片长轮询适配 relay 30s 响应超时，退出码按 M4 §4.2：
// executed→0；rejected/failed/cancelled/expired/超时→13；网络/远端错误→1。

const (
	approvalWaitDefaultTimeout = 5 * time.Minute
	approvalWaitMaxTimeout     = 30 * time.Minute
	approvalWaitSliceTimeout   = 20 * time.Second
)

// approvalWaitSliceDuration 是分片轮询的请求时长（包级 var 供测试缩短）。
var approvalWaitSliceDuration = approvalWaitSliceTimeout

const agentCLIApprovalUsage = `usage:
  mindfs approval list   [--root R] [--status S] [--json] [--node N]
  mindfs approval get    <id> [--json] [--node N]
  mindfs approval wait   <id> [--timeout 5m] [--json] [--node N]
  mindfs approval cancel <id> [--node N]

  list    本账户审批卡（增量：updated_at 升序）
  get     单卡详情
  wait    长轮询直到落终态；总预算 --timeout 默认 5m、上限 30m，每片最多 20s。
          executed 退 0；rejected/failed/cancelled/expired 或预算耗尽退 13。
  cancel  撤回自己的 pending 卡
`

type approvalCLIFlags struct {
	root    string
	node    string
	status  string
	timeout string
	json    bool
}

func parseApprovalFlags(args []string, usage string) (*approvalCLIFlags, []string, error) {
	f := &approvalCLIFlags{}
	positional, err := parseKanbanArgs(args, usage,
		map[string]*string{
			"--root": &f.root, "--node": &f.node, "--status": &f.status, "--timeout": &f.timeout,
		},
		map[string]*bool{"--json": &f.json})
	if err != nil {
		return nil, nil, err
	}
	return f, positional, nil
}

func agentCLIApproval(args []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, agentCLIApprovalUsage)
		return exitUsage
	}
	sub, rest := args[0], args[1:]
	if sub == "--help" || sub == "-h" || sub == "help" {
		_, _ = fmt.Fprint(stdout, agentCLIApprovalUsage)
		return exitOK
	}
	f, positional, err := parseApprovalFlags(rest, agentCLIApprovalUsage)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	node := firstNonEmpty(f.node, client.node)

	switch sub {
	case "list":
		if len(positional) != 0 {
			return usageErr(stderr, agentCLIApprovalUsage)
		}
		q := url.Values{}
		setQuery(q, "root", firstNonEmpty(f.root, client.root))
		setQuery(q, "status", f.status)
		return approvalSimpleRequest(client, http.MethodGet, withQuery("/local/api/agent/approvals", q), node, f.json, stdout, stderr)
	case "get":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIApprovalUsage)
		}
		path := approvalGatewayPath(positional[0], "", node)
		return approvalSimpleRequest(client, http.MethodGet, path, node, f.json, stdout, stderr)
	case "cancel":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIApprovalUsage)
		}
		path := approvalGatewayPath(positional[0], "cancel", node)
		return approvalSimpleRequest(client, http.MethodPost, path, node, f.json, stdout, stderr)
	case "wait":
		if len(positional) != 1 {
			return usageErr(stderr, agentCLIApprovalUsage)
		}
		total, err := parseApprovalWaitTimeout(f.timeout)
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		return waitApproval(context.Background(), client, positional[0], node, total, f.json, stdout, stderr)
	default:
		return usageErr(stderr, agentCLIApprovalUsage)
	}
}

func parseApprovalWaitTimeout(raw string) (time.Duration, error) {
	if raw == "" {
		return approvalWaitDefaultTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, &agentUsageError{err: fmt.Errorf("invalid --timeout %q: %w\n%s", raw, err, agentCLIApprovalUsage)}
	}
	if d <= 0 || d > approvalWaitMaxTimeout {
		return 0, &agentUsageError{err: fmt.Errorf("--timeout %q must be within (0, %s]\n%s", raw, approvalWaitMaxTimeout, agentCLIApprovalUsage)}
	}
	return d, nil
}

func approvalGatewayPath(id, suffix, node string) string {
	path := "/local/api/agent/approvals/" + url.PathEscape(id)
	if suffix != "" {
		path += "/" + suffix
	}
	if node != "" {
		path += "?node=" + url.QueryEscape(node)
	}
	return path
}

// waitApproval 分片轮询 approvals/{id}/wait，直到终态或预算耗尽。
// executed→0；rejected/failed/cancelled/expired→13；预算耗尽→13；ctx 打断→130。
func waitApproval(ctx context.Context, client *agentCLIClient, id, node string, total time.Duration, jsonOut bool, stdout, stderr io.Writer) int {
	start := time.Now()
	var lastApproval map[string]any
	for {
		if err := ctx.Err(); err != nil {
			fmt.Fprintln(stderr, "已中断等待（审批卡仍在；稍后 mindfs approval get 查看）")
			return 130
		}
		remaining := total - time.Since(start)
		if remaining <= 0 {
			// §4.2：超时退出码 13 且 stdout 打最后一行状态，让调用方知道卡在哪。
			approvalPrintLastStatus(stdout, jsonOut, lastApproval)
			fmt.Fprintln(stderr, "等待超时：审批卡仍在 pending；稍后 mindfs approval get 查看")
			return exitDenied
		}
		slice := remaining
		if slice > approvalWaitSliceDuration {
			slice = approvalWaitSliceDuration
		}
		q := url.Values{}
		q.Set("timeout", strconv.Itoa(max(1, int((slice+500*time.Millisecond).Seconds())))+"s")
		path := withQuery(approvalGatewayPath(id, "wait", node), q)
		var result map[string]any
		if _, err := client.Do(ctx, http.MethodGet, path, nil, &result); err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(stderr, "已中断等待（审批卡仍在；稍后 mindfs approval get 查看）")
				return 130
			}
			return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
		}
		approval, _ := result["approval"].(map[string]any)
		if approval != nil {
			lastApproval = approval
		}
		if timedOut, _ := result["timed_out"].(bool); timedOut {
			continue
		}
		status := strOf(approval["status"])
		switch status {
		case "executed":
			approvalPrintResult(stdout, jsonOut, approval)
			return exitOK
		case "rejected", "cancelled", "expired":
			fmt.Fprintf(stderr, "%s: approval %s not executed\n", status, id)
			return exitDenied
		case "failed":
			fmt.Fprintf(stderr, "failed: %s\n", firstNonEmpty(strOf(approval["execution_error"]), "execution failed"))
			return exitDenied
		default:
			// pending / approved（执行器未落地）：预算内继续下一片。
		}
	}
}

// approvalPrintLastStatus 在 --timeout 用尽时把最后一片看到的状态写到 stdout。
func approvalPrintLastStatus(stdout io.Writer, jsonOut bool, approval map[string]any) {
	if approval == nil {
		return
	}
	if jsonOut {
		printCLIOutput(stdout, false, map[string]any{"approval": approval}, nil)
		return
	}
	fmt.Fprintln(stdout, firstNonEmpty(strOf(approval["status"]), "pending"))
}

func approvalSimpleRequest(client *agentCLIClient, method, path string, node string, jsonOut bool, stdout, stderr io.Writer) int {
	var out map[string]any
	if _, err := client.Do(context.Background(), method, path, nil, &out); err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	printCLIOutput(stdout, false, out, nil)
	return exitOK
}

func approvalPrintResult(stdout io.Writer, jsonOut bool, approval map[string]any) {
	if jsonOut {
		printCLIOutput(stdout, false, map[string]any{"approval": approval}, nil)
		return
	}
	if summary := strOf(approval["summary"]); summary != "" {
		fmt.Fprintln(stdout, summary)
	} else {
		fmt.Fprintln(stdout, "approval executed")
	}
}
