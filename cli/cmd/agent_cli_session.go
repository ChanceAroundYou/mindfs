package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 跨节点 session 子命令（M2 Task 8，CUSTOM(G-WN)）。契约锁定见
// docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance-m2-interfaces.md §2.5/§5.2：
// CLI 只是 /local/api/agent/sessions 网关的薄客户端；sender 信封由网关注入，
// CLI 只声明 reply_mode。--wait 用 20s 分片轮询适配 relay 30s 响应超时。

const sessionWaitDefaultTimeout = 5 * time.Minute
const sessionWaitMaxTimeout = 30 * time.Minute
const sessionWaitSliceTimeout = 20 * time.Second

// sessionWaitSliceDuration 是分片轮询的请求时长（包级 var 供测试缩短）。
var sessionWaitSliceDuration = sessionWaitSliceTimeout

const agentCLISessionUsage = `usage:
  mindfs session list [--limit N] [--root R]
  mindfs session get <key> --root R
  mindfs session read <key> --root R [--tail N] [--max-chars N]
  mindfs session create --agent A --root R [--model M] [--name N] [--mode M] [--effort E] [--worktree-mode W] [--branch B]
  mindfs session send <key> <message...> --root R [--wait] [--timeout 5m]
  mindfs session fork <key> --root R --seq N
  mindfs session compact <key> --root R
  mindfs session archive <key> --root R [--unarchive]
  mindfs session delete <key> --root R
  mindfs session repoint <key> --root R [--agent-session-id S] [--target-path P]
  mindfs session diagnose [<key>] [--root R]

  --wait 总预算 --timeout 默认 5m，上限 30m；每片最多 20s，超时/等答退 13，
  等待被打断退 130。任务会话拒收 agent 消息（409），改走 mindfs task message。
`

// agentCLISession 解析 session 子命令并返回退出码。
func agentCLISession(args []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, agentCLISessionUsage)
		return exitUsage
	}
	sub, rest := args[0], args[1:]
	if sub == "--help" || sub == "-h" || sub == "help" {
		fmt.Fprint(stdout, agentCLISessionUsage)
		return exitOK
	}
	flags, positional, err := parseSessionFlags(rest)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	root := firstNonEmpty(flags.root, client.root)
	node := firstNonEmpty(flags.node, client.node)

	switch sub {
	case "list":
		if len(positional) != 0 {
			return sessionUsage(stderr, "usage: mindfs session list")
		}
		q := rootQuery(root)
		setQuery(q, "limit", flags.limit)
		return sessionSimpleRequest(client, http.MethodGet, withQuery(sessionGatewayPath("sessions", "", node), q), nil, flags, stdout, stderr)
	case "get":
		if len(positional) != 1 {
			return sessionUsage(stderr, "usage: mindfs session get <key>")
		}
		return sessionSimpleRequest(client, http.MethodGet, withQuery(sessionGatewayPath("sessions", positional[0], node), rootQuery(root)), nil, flags, stdout, stderr)
	case "read":
		if len(positional) != 1 {
			return sessionUsage(stderr, "usage: mindfs session read <key>")
		}
		q := url.Values{}
		setQuery(q, "root", root)
		setQuery(q, "tail", flags.tail)
		setQuery(q, "max_chars", flags.maxChars)
		return sessionSimpleRequest(client, http.MethodGet, withQuery(sessionGatewayPath("sessions", positional[0]+"/messages", node), q), nil, flags, stdout, stderr)
	case "create":
		if flags.agent == "" {
			return sessionUsage(stderr, "usage: mindfs session create --agent A --root R")
		}
		if root == "" {
			return sessionUsage(stderr, "mindfs session create requires --root")
		}
		body := map[string]any{"root_id": root, "agent": flags.agent}
		copySessionCreateFields(body, flags)
		return sessionSimpleRequest(client, http.MethodPost, sessionGatewayPath("sessions", "", node), body, flags, stdout, stderr)
	case "send":
		return sessionSend(positional, flags, client, stdout, stderr)
	case "fork":
		if len(positional) != 1 {
			return sessionUsage(stderr, "usage: mindfs session fork <key>")
		}
		if root == "" {
			return sessionUsage(stderr, "mindfs session fork requires --root")
		}
		seq, err := strconv.Atoi(flags.seq)
		if err != nil || seq <= 0 {
			return sessionUsage(stderr, "mindfs session fork requires --seq N (N > 0)")
		}
		body := map[string]any{"root_id": root, "session_key": positional[0], "seq": seq}
		return sessionSimpleRequest(client, http.MethodPost, sessionGatewayPath("sessions", "fork", node), body, flags, stdout, stderr)
	case "compact":
		if len(positional) != 1 {
			return sessionUsage(stderr, "usage: mindfs session compact <key>")
		}
		if root == "" {
			return sessionUsage(stderr, "mindfs session compact requires --root")
		}
		return sessionSimpleRequest(client, http.MethodPost, withQuery(sessionGatewayPath("sessions", positional[0]+"/compact", node), rootQuery(root)), nil, flags, stdout, stderr)
	case "archive":
		if len(positional) != 1 {
			return sessionUsage(stderr, "usage: mindfs session archive <key>")
		}
		if root == "" {
			return sessionUsage(stderr, "mindfs session archive requires --root")
		}
		body := map[string]any{"archived": !flags.unarchive}
		return sessionSimpleRequest(client, http.MethodPost, withQuery(sessionGatewayPath("sessions", positional[0]+"/archive", node), rootQuery(root)), body, flags, stdout, stderr)
	case "delete":
		if len(positional) != 1 {
			return sessionUsage(stderr, "usage: mindfs session delete <key>")
		}
		if root == "" {
			return sessionUsage(stderr, "mindfs session delete requires --root")
		}
		return sessionSimpleRequest(client, http.MethodDelete, withQuery(sessionGatewayPath("sessions", positional[0], node), rootQuery(root)), nil, flags, stdout, stderr)
	case "repoint":
		if len(positional) != 1 {
			return sessionUsage(stderr, "usage: mindfs session repoint <key>")
		}
		if root == "" {
			return sessionUsage(stderr, "mindfs session repoint requires --root")
		}
		body := map[string]any{"root_id": root}
		setQueryBody(body, "agent_session_id", flags.agentSessionID)
		setQueryBody(body, "target_path", flags.targetPath)
		return sessionSimpleRequest(client, http.MethodPost, sessionGatewayPath("sessions", positional[0]+"/repoint", node), body, flags, stdout, stderr)
	case "diagnose":
		q := rootQuery(root)
		if len(positional) == 1 {
			setQuery(q, "session", positional[0])
		}
		return sessionSimpleRequest(client, http.MethodGet, withQuery(sessionGatewayPath("sessions", "maintenance/diagnose", node), q), nil, flags, stdout, stderr)
	default:
		return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("unknown session subcommand %q\n%s", sub, agentCLISessionUsage)})
	}
}

type sessionCLIFlags struct {
	root, node      string
	limit, tail     string
	maxChars        string
	seq             string
	wait            bool
	timeout         string
	unarchive       bool
	agent, model    string
	name, mode      string
	effort          string
	worktreeMode    string
	branch          string
	agentSessionID  string
	targetPath      string
	json, quiet     bool
	noColor, colour bool
}

func parseSessionFlags(args []string) (sessionCLIFlags, []string, error) {
	var f sessionCLIFlags
	var positional []string
	valueFlags := map[string]*string{
		"--root": &f.root, "--node": &f.node, "--limit": &f.limit, "--tail": &f.tail,
		"--max-chars": &f.maxChars, "--seq": &f.seq, "--timeout": &f.timeout,
		"--agent": &f.agent, "--model": &f.model, "--name": &f.name, "--mode": &f.mode,
		"--effort": &f.effort, "--worktree-mode": &f.worktreeMode, "--branch": &f.branch,
		"--agent-session-id": &f.agentSessionID, "--target-path": &f.targetPath,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if key, val, ok := splitSessionFlagKV(arg, valueFlags); ok {
			*key = val
			continue
		}
		if target, ok := valueFlags[arg]; ok {
			if i+1 >= len(args) {
				return f, nil, &agentUsageError{err: fmt.Errorf("flag %s requires a value\n%s", arg, agentCLISessionUsage)}
			}
			i++
			*target = args[i]
			continue
		}
		switch arg {
		case "--wait":
			f.wait = true
		case "--unarchive":
			f.unarchive = true
		case "--json":
			f.json = true
		case "--quiet":
			f.quiet = true
		case "--no-color":
			f.noColor = true
		case "--colour", "--color":
			f.colour = true
		default:
			if strings.HasPrefix(arg, "-") && arg != "-" {
				return f, nil, &agentUsageError{err: fmt.Errorf("unknown flag %q\n%s", arg, agentCLISessionUsage)}
			}
			positional = append(positional, arg)
		}
	}
	return f, positional, nil
}

func splitSessionFlagKV(arg string, valueFlags map[string]*string) (*string, string, bool) {
	for key, target := range valueFlags {
		if strings.HasPrefix(arg, key+"=") {
			return target, arg[len(key)+1:], true
		}
	}
	return nil, "", false
}

func copySessionCreateFields(body map[string]any, f sessionCLIFlags) {
	for key, val := range map[string]string{
		"model": f.model, "name": f.name, "mode": f.mode, "effort": f.effort,
		"worktree_mode": f.worktreeMode, "branch": f.branch,
	} {
		if val != "" {
			body[key] = val
		}
	}
}

// sessionSend 留言并按 --wait 决定是否进入分片等答循环。
func sessionSend(positional []string, f sessionCLIFlags, client *agentCLIClient, stdout, stderr io.Writer) int {
	if len(positional) < 2 {
		return sessionUsage(stderr, "usage: mindfs session send <key> <message...> --root R [--wait]")
	}
	if f.root == "" && client.root == "" {
		return sessionUsage(stderr, "mindfs session send requires --root")
	}
	root := firstNonEmpty(f.root, client.root)
	replyMode := "async"
	total := sessionWaitDefaultTimeout
	if f.wait {
		replyMode = "wait"
		var err error
		if total, err = parseSessionWaitTimeout(f.timeout); err != nil {
			return agentCLIExitWithError(stderr, err)
		}
	}
	body := map[string]any{
		"root_id": root,
		"message": strings.Join(positional[1:], " "),
		"sender":  map[string]any{"reply_mode": replyMode},
	}
	node := firstNonEmpty(f.node, client.node)
	var resp map[string]any
	exit, err := client.Do(context.Background(), http.MethodPost,
		withQuery(sessionGatewayPath("sessions", positional[0]+"/messages", node), rootQuery(root)),
		body, &resp)
	if err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	requestID := strOf(resp["request_id"])
	if f.json {
		printCLIOutput(stdout, false, resp, nil)
	} else if !f.quiet {
		fmt.Fprintf(stdout, "已提交 request=%s turn=%d\n", requestID, toInt(resp["turn_seq"]))
	}
	if !f.wait {
		return exit
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return waitSessionTurn(ctx, client, positional[0], requestID, root, node, total, f.json, stdout, stderr)
}

func parseSessionWaitTimeout(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return sessionWaitDefaultTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, &agentUsageError{err: fmt.Errorf("invalid --timeout %q: %w\n%s", raw, err, agentCLISessionUsage)}
	}
	if d <= 0 || d > sessionWaitMaxTimeout {
		return 0, &agentUsageError{err: fmt.Errorf("--timeout %q must be within (0, %s]\n%s", raw, sessionWaitMaxTimeout, agentCLISessionUsage)}
	}
	return d, nil
}

// waitSessionTurn 用 sessionWaitSliceDuration 分片轮询 turns/{id}/wait，
// 适配 relay 30s 响应超时。终态映射：completed→0；failed/cancelled→1；
// awaiting_user/timeout/预算耗尽→13；ctx 打断→130。
func waitSessionTurn(ctx context.Context, client *agentCLIClient, key, requestID, root, node string, total time.Duration, jsonOut bool, stdout, stderr io.Writer) int {
	start := time.Now()
	targetNode := firstNonEmpty(node, client.node)
	for {
		if err := ctx.Err(); err != nil {
			fmt.Fprintln(stderr, "已中断等待（turn 仍在运行；稍后 mindfs session read 查看）")
			return 130
		}
		remaining := total - time.Since(start)
		if remaining <= 0 {
			fmt.Fprintln(stderr, "等待超时：turn 仍在运行；稍后 mindfs session read 查看")
			return exitDenied
		}
		slice := remaining
		if slice > sessionWaitSliceDuration {
			slice = sessionWaitSliceDuration
		}
		q := rootQuery(root)
		setQuery(q, "timeout", strconv.Itoa(max(1, int((slice+500*time.Millisecond).Seconds())))+"s")
		path := withQuery(sessionGatewayPath("sessions", key+"/turns/"+url.PathEscape(requestID)+"/wait", targetNode), q)
		var result map[string]any
		if _, err := client.Do(ctx, http.MethodGet, path, nil, &result); err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(stderr, "已中断等待（turn 仍在运行；稍后 mindfs session read 查看）")
				return 130
			}
			return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
		}
		status := strOf(result["status"])
		switch status {
		case "completed":
			if jsonOut {
				printCLIOutput(stdout, false, result, nil)
			} else if reply := strOf(result["reply_text"]); reply != "" {
				fmt.Fprintln(stdout, reply)
			} else {
				fmt.Fprintln(stdout, "(回合完成，无回复文本)")
			}
			return exitOK
		case "failed", "cancelled":
			fmt.Fprintf(stderr, "%s: %s\n", status, firstNonEmpty(strOf(result["error"]), strOf(result["error_message"]), "no error message"))
			return exitRuntime
		case "awaiting_user":
			fmt.Fprintf(stderr, "awaiting_user: %s\n", firstNonEmpty(strOf(result["question_summary"]), "agent is waiting for user input"))
			return exitDenied
		case "timeout":
			// 服务端单片超时但 turn 未终态：预算内继续下一片。
			continue
		default:
			// queued / running / 未知状态一律继续轮询。
		}
	}
}

func sessionSimpleRequest(client *agentCLIClient, method, path string, body any, f sessionCLIFlags, stdout, stderr io.Writer) int {
	var out map[string]any
	if _, err := client.Do(context.Background(), method, path, body, &out); err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	if f.json {
		printCLIOutput(stdout, false, out, nil)
		return exitOK
	}
	if !f.quiet {
		encoded, err := json.Marshal(out)
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		fmt.Fprintln(stdout, string(encoded))
	}
	return exitOK
}

func sessionUsage(stderr io.Writer, msg string) int {
	return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("%s\n%s", msg, agentCLISessionUsage)})
}

// sessionGatewayPath 拼网关路径：sessions 域 + 后缀 + node 透传。
func sessionGatewayPath(domain, suffix, node string) string {
	path := "/local/api/agent/" + domain
	if suffix != "" {
		path += "/" + suffix
	}
	if node != "" {
		path += "?node=" + url.QueryEscape(node)
	}
	return path
}

func rootQuery(root string) url.Values {
	q := url.Values{}
	setQuery(q, "root", root)
	return q
}

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + q.Encode()
}

func setQuery(q url.Values, key, val string) {
	if val != "" {
		q.Set(key, val)
	}
}

func setQueryBody(body map[string]any, key, val string) {
	if val != "" {
		body[key] = val
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}
