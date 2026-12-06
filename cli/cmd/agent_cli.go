package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"mindfs/internal/agentskills"
	"mindfs/server/app"
)

// Meta-Harness CLI 的共享回环客户端与全局契约。
//
// 设计口径（docs/superpowers/specs/2026-12-06-meta-harness-cli-and-governance-design.md §5.1/§5.4）：
//   - 基址解析顺序：MINDFS_ADDR → 本机 local-cli-tokens.json 记录 → 127.0.0.1:7331；
//   - 所有网关请求都带本机 CLI 令牌（X-MindFS-Local-CLI-Token）与可选调用者令牌
//     （X-MindFS-Caller-Token）；stdin/stdout 都是 TTY 时再带 X-MindFS-CLI-TTY: 1，
//     网关据此把无令牌调用者判成 operator_tty 而不是 headless；
//   - 退出码是稳定契约：0 成功 / 1 运行时错误 / 2 用法错误 / 10 worker 软闸 /
//     11 已升级 Router / 12 已建审批卡 / 13 拒绝·fail-closed·CAS 过期·超时。

const (
	// localCLIHeaderName 与 server/internal/api 的 localCLIHeaderName 同名同值。
	localCLIHeaderName = "X-MindFS-Local-CLI-Token"
	// callerTokenHeaderName 与 server/internal/api 的 callerTokenHeaderName 同名同值。
	callerTokenHeaderName = "X-MindFS-Caller-Token"
	// cliTTYHeaderName 让网关把无令牌调用者判成人工终端。
	cliTTYHeaderName = "X-MindFS-CLI-TTY"
	// cliDefaultAddr 是无任何本地记录时的兜底地址（与 --addr 缺省一致）。
	cliDefaultAddr = "127.0.0.1:7331"
)

// 稳定退出码（设计 §5.4）。
const (
	exitOK            = 0
	exitRuntime       = 1
	exitUsage         = 2
	exitWorkerConfirm = 10
	exitEscalated     = 11
	exitApprovalPend  = 12
	exitDenied        = 13
)

// agentCLIClient 是打本机 /local/api/agent/* 网关的瘦客户端。
// 后续 session / task / workflow / schedule / approval 子命令都复用它，
// 因此这里只放传输与退出码映射，不放任何业务解析。
type agentCLIClient struct {
	baseURL    string
	localToken string
	// callerToken 来自 --caller-token 或 MINDFS_CALLER_TOKEN；空 = 无调用者身份
	// （网关按 headless / operator_tty 处理）。
	callerToken string
	tty         bool
	http        *http.Client
}

// agentGatewayError 是网关返回的结构化失败。exitCode 由 Do 按状态码与
// action_status 映射后挂在上面，命令层只需要打印并原样退出。
type agentGatewayError struct {
	Status   int
	Action   string
	Code     string
	Message  string
	ExitCode int
	Body     json.RawMessage
}

func (e *agentGatewayError) Error() string {
	parts := make([]string, 0, 3)
	if e.Message != "" {
		parts = append(parts, e.Message)
	} else if len(e.Body) > 0 {
		parts = append(parts, string(e.Body))
	}
	if e.Action != "" {
		parts = append(parts, "action_status="+e.Action)
	}
	if e.Code != "" {
		parts = append(parts, "code="+e.Code)
	}
	if len(parts) == 0 {
		return fmt.Sprintf("gateway returned %d", e.Status)
	}
	return strings.Join(parts, "; ")
}

// newAgentCLIClient 按设计 §5.1 的顺序解析基址并组装客户端。
// addrOverride 仅用于只读排障（--addr）；调用者令牌从 flag 或 MINDFS_CALLER_TOKEN 取。
func newAgentCLIClient(addrOverride string) (*agentCLIClient, error) {
	base, err := resolveAgentCLIAddr(addrOverride)
	if err != nil {
		return nil, err
	}
	localToken := ""
	if ep, err := app.ReadLocalCLIEndpoint(""); err == nil {
		localToken = strings.TrimSpace(ep.Token)
		if base == "" {
			base = agentCLIBaseURL(ep)
		}
	}
	if base == "" {
		base = "http://" + cliDefaultAddr
	}
	callerToken := strings.TrimSpace(os.Getenv("MINDFS_CALLER_TOKEN"))
	return &agentCLIClient{
		baseURL:     strings.TrimRight(base, "/"),
		localToken:  localToken,
		callerToken: callerToken,
		tty:         agentCLIIsTTY(),
		http:        &http.Client{Timeout: 60 * time.Second},
	}, nil
}

// resolveAgentCLIAddr 返回 CLI 要打的基址。显式 --addr 优先；否则读
// MINDFS_ADDR；都没有时返回空串，由调用方回落到 token 记录或默认地址。
func resolveAgentCLIAddr(addrOverride string) (string, error) {
	if addr := strings.TrimSpace(addrOverride); addr != "" {
		return normalizeAgentCLIBase(addr)
	}
	if addr := strings.TrimSpace(os.Getenv("MINDFS_ADDR")); addr != "" {
		return normalizeAgentCLIBase(addr)
	}
	return "", nil
}

// normalizeAgentCLIBase 把 host:port / path 形式的地址补成完整 URL。
// 受管 harness 拿到的是 127.0.0.1:7331 这种裸地址，缺 scheme 就按 http 补。
func normalizeAgentCLIBase(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", errors.New("empty address")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return "", fmt.Errorf("invalid address %q: %w", addr, err)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid address %q: missing host", addr)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// agentCLIBaseURL 由 token 记录（地址 + 部署前缀 + TLS）拼出基址。
// 前缀构建（如 /mindfs）必须带上，否则网关路由 404。
func agentCLIBaseURL(ep app.LocalCLIEndpoint) string {
	scheme := "http"
	if ep.TLS {
		scheme = "https"
	}
	return scheme + "://" + strings.TrimRight(ep.Addr, "/") + "/" + strings.Trim(strings.TrimSpace(ep.Prefix), "/")
}

// agentCLIIsTTY 只有 stdin 与 stdout 都是 TTY 才返回 true：
// 交互式人工终端才允许被判成 operator_tty，脚本 / agent 子进程一律按非 TTY。
func agentCLIIsTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil || (fi.Mode()&os.ModeCharDevice) == 0 {
		return false
	}
	fi, err = os.Stdout.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

// Do 发一次网关请求并把 JSON 响应解进 out（可为 nil）。
// 返回值是稳定退出码：0 成功；非 0 时 err 非空，err 的类型是 *agentGatewayError。
func (c *agentCLIClient) Do(ctx context.Context, method, path string, body any, out any) (int, error) {
	if c == nil {
		return exitRuntime, errors.New("agent CLI client not initialized")
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return exitUsage, fmt.Errorf("encode request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return exitRuntime, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.localToken != "" {
		req.Header.Set(localCLIHeaderName, c.localToken)
	}
	if c.callerToken != "" {
		req.Header.Set(callerTokenHeaderName, c.callerToken)
	}
	if method != http.MethodGet {
		// 写操作在网关侧还要过 X-MindFS-Local: 1 这道回环写门禁。
		req.Header.Set("X-MindFS-Local", "1")
	}
	if c.tty {
		req.Header.Set(cliTTYHeaderName, "1")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return exitRuntime, fmt.Errorf("connect %s: %w", c.baseURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return exitRuntime, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return 0, gatewayErrorFrom(resp.StatusCode, raw)
	}
	// 治理状态（warn_confirm / escalated / pending_approval / rejected /
	// fail_closed / timeout）由网关在 2xx 正文里返回：HTTP 层成功不等于
	// 治理层放行，必须映射成 10/11/12/13，否则 worker 软闸会被静默吞掉。
	if err := gatewayActionStatusError(raw); err != nil {
		return exitCodeForError(err), err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return exitRuntime, fmt.Errorf("decode response: %w", err)
		}
	}
	return exitOK, nil
}

// gatewayActionStatusError 从成功响应正文里提取治理 action_status。
// 命中枚举返回带退出码的 *agentGatewayError；未命中返回 nil（真成功）。
func gatewayActionStatusError(body []byte) error {
	var payload struct {
		ActionStatus string `json:"action_status"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	switch strings.TrimSpace(payload.ActionStatus) {
	case "warn_confirm", "escalated", "pending_approval", "rejected", "fail_closed", "timeout":
	default:
		return nil
	}
	return gatewayErrorFrom(http.StatusOK, body)
}

// gatewayErrorFrom 把网关响应映射成带退出码的结构化错误。
// 状态码优先（401 = 令牌过期，附续期提示）；2xx/3xx 里再看 action_status 治理枚举。
func gatewayErrorFrom(status int, body []byte) error {
	var payload struct {
		Error        string          `json:"error"`
		Code         string          `json:"code"`
		Message      string          `json:"message"`
		ActionStatus string          `json:"action_status"`
		Full         json.RawMessage `json:"-"`
	}
	_ = json.Unmarshal(body, &payload)
	payload.Full = append(json.RawMessage{}, body...)

	gw := &agentGatewayError{
		Status:  status,
		Action:  strings.TrimSpace(payload.ActionStatus),
		Code:    strings.TrimSpace(payload.Code),
		Message: strings.TrimSpace(payload.Message),
		Body:    json.RawMessage(body),
	}
	if status == http.StatusUnauthorized && strings.TrimSpace(payload.Error) == "caller_token_expired" {
		gw.Message = strings.TrimSpace(payload.Error)
		gw.ExitCode = exitRuntime
		return gw
	}
	switch gw.Action {
	case "warn_confirm":
		gw.ExitCode = exitWorkerConfirm
	case "escalated":
		gw.ExitCode = exitEscalated
	case "pending_approval":
		gw.ExitCode = exitApprovalPend
	case "rejected", "fail_closed", "timeout":
		gw.ExitCode = exitDenied
	default:
		gw.ExitCode = exitRuntime
	}
	if gw.Message == "" {
		gw.Message = strings.TrimSpace(payload.Error)
	}
	return gw
}

// exitCodeForError 把任意错误折成退出码：网关错误用自带映射（含成功正文里的
// action_status），用法错误（含包装后的）固定 2，nil 与其余按 0/1。
func exitCodeForError(err error) int {
	if err == nil {
		return exitOK
	}
	var gw *agentGatewayError
	if errors.As(err, &gw) {
		return gw.ExitCode
	}
	var usage *agentUsageError
	if errors.As(err, &usage) {
		return exitUsage
	}
	return exitRuntime
}

// printCLIOutput 是 Tasks 8/11/15b 共用的输出契约：
// TTY 或 --json=false 走 tableFn（人类表格）；否则打紧凑 JSON。
// tableFn 为 nil 时（未来纯 JSON 命令）两种模式都打 JSON。
func printCLIOutput(stdout io.Writer, isTTY bool, data any, tableFn func(io.Writer) error) {
	if tableFn != nil && (isTTY || !agentCLIWantsJSON) {
		_ = tableFn(stdout)
		return
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		fmt.Fprintf(stdout, "{\"error\":%q}\n", err.Error())
		return
	}
	_, _ = stdout.Write(encoded)
	_, _ = stdout.Write([]byte("\n"))
}

// agentCLIWantsJSON 由 --json 全局标志设定。缺省：非 TTY 默认 JSON，TTY 默认表格。
var agentCLIWantsJSON bool

// agentCLIExitWithError 打印错误到 stderr 并返回退出码。
func agentCLIExitWithError(stderr io.Writer, err error) int {
	if err == nil {
		return exitOK
	}
	_, _ = fmt.Fprintln(stderr, "error:", err.Error())
	return exitCodeForError(err)
}

// runAgentCLICommand 是 main 侧入口：解析全局标志后分发到具体命令。
// 返回的 exit code 由 handleCLICommands 转成 os.Exit。
func runAgentCLICommandWith(args []string, stdout, stderr io.Writer, addrOverride, localToken, callerToken string, tty bool) int {
	verb, rest, handled := splitAgentCLIVerb(args)
	if !handled {
		return exitOK
	}
	agentCLIWantsJSON = !tty // 非 TTY 默认 JSON；TTY 默认表格；--json 在子命令里覆盖
	for _, arg := range rest {
		if arg == "--json" {
			agentCLIWantsJSON = true
		}
	}
	client, err := newAgentCLIClientForTest(addrOverride, localToken, callerToken, tty)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}

	switch verb {
	case "whoami":
		return agentCLIWhoami(client, stdout, stderr)
	case "status":
		return agentCLIStatus(client, stdout, stderr)
	case "nodes", "node":
		return agentCLINodes(verb, rest, client, stdout, stderr)
	case "roots", "root":
		return agentCLIRoots(verb, rest, client, stdout, stderr)
	case "skill":
		return agentCLISkill(rest, stdout, stderr)
	default:
		// splitAgentCLIVerb 已保证这里不会进来；留作防御。
		return exitUsage
	}
}

// newAgentCLIClientForTest 组装客户端，但允许测试直接注入地址与令牌，
// 免得每条命令测试都要写 token 文件。
func newAgentCLIClientForTest(addrOverride, localToken, callerToken string, tty bool) (*agentCLIClient, error) {
	base, err := resolveAgentCLIAddr(addrOverride)
	if err != nil {
		return nil, err
	}
	if base == "" {
		if ep, err := app.ReadLocalCLIEndpoint(""); err == nil {
			base = agentCLIBaseURL(ep)
			if localToken == "" {
				localToken = ep.Token
			}
		}
	}
	if base == "" {
		base = "http://" + cliDefaultAddr
	}
	if callerToken == "" {
		callerToken = strings.TrimSpace(os.Getenv("MINDFS_CALLER_TOKEN"))
	}
	return &agentCLIClient{
		baseURL:     strings.TrimRight(base, "/"),
		localToken:  localToken,
		callerToken: callerToken,
		tty:         tty,
		http:        &http.Client{Timeout: 60 * time.Second},
	}, nil
}

// parseAgentCLIGlobals 抽出全局标志。这里只认 --json；
// 其余全局标志（--node / --root / --confirm …）由后续任务按域接入，
// 未知参数一律忽略，命令层自己用 flag.NewFlagSet 严格校验位置参数。
type agentCLIGlobals struct {
	json bool
}

func parseAgentCLIGlobals(args []string) agentCLIGlobals {
	var out agentCLIGlobals
	for _, arg := range args {
		if arg == "--json" {
			out.json = true
		}
	}
	return out
}

// splitAgentCLIVerb 判断首参是不是 Meta-Harness CLI 的域命令。
// 域命令（node/root 等）即使子动作未知也算 handled，由命令层打用法并退 2——
// 未知子动作落回 daemon 启动路径只会更糟。
//
// 兼容红线：位置参数 <rootid>、legacy `<rootid> -task <n>`、-status、profile、
// agents-config-sync 等存量入口都必须 handled=false，落回原分发链。
func splitAgentCLIVerb(args []string) (verb string, rest []string, handled bool) {
	if len(args) == 0 {
		return "", nil, false
	}
	switch args[0] {
	case "whoami", "status", "skill", "node", "nodes", "root", "roots":
		return args[0], args[1:], true
	default:
		return "", nil, false
	}
}

// agentCLIWhoami 打印调用者身份（网关按令牌解析，客户端不自报角色）。
func agentCLIWhoami(client *agentCLIClient, stdout, stderr io.Writer) int {
	var identity map[string]any
	exit, err := client.Do(context.Background(), http.MethodGet, "/local/api/agent/whoami", nil, &identity)
	if err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	printCLIOutput(stdout, !agentCLIWantsJSON, identity, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "node:    %s\nrole:    %s\nroot_id: %s\nsession: %s\ntask_id: %s\nuser:    %s\n",
			strOf(identity["node_name"]), strOf(identity["role"]), strOf(identity["root_id"]),
			strOf(identity["session_key"]), strOf(identity["task_id"]), strOf(identity["user_id"]))
		return err
	})
	return exit
}

// wrapCallerTokenHint 把 401 caller_token_expired 翻成人话：令牌只活在守护进程内存里，
// 重启即失效，重新走会话入口即可，不是权限问题。
func wrapCallerTokenHint(err error) error {
	var gw *agentGatewayError
	if errors.As(err, &gw) && gw.Status == http.StatusUnauthorized && gw.Action == "" && gw.Code == "" &&
		strings.Contains(gw.Message, "caller_token_expired") {
		return fmt.Errorf("%s (daemon restarted; re-enter the session to get a fresh caller token)", gw.Message)
	}
	return err
}

// agentCLIRouting 处理 status / nodes / node / roots / root 五个只读域。
func agentCLIRouting(verb string, rest []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	switch verb {
	case "status":
		return agentCLIStatus(client, stdout, stderr)
	case "nodes", "node":
		return agentCLINodes(verb, rest, client, stdout, stderr)
	default: // roots / root
		return agentCLIRoots(verb, rest, client, stdout, stderr)
	}
}

var _ = agentCLIRouting // 核心域分发在 agent_cli_core.go 的 agentCLIDispatch 里逐个展开；此函数保留给后续域复用。

var _ = agentCLIRouting

func agentCLIStatus(client *agentCLIClient, stdout, stderr io.Writer) int {
	var status map[string]any
	exit, err := client.Do(context.Background(), http.MethodGet, "/local/api/agent/status", nil, &status)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	printCLIOutput(stdout, !agentCLIWantsJSON, status, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "role:    %s\nversion: %s\naddr:    %s\ncontroller: %s\n",
			strOf(status["role"]), strOf(status["version"]), strOf(status["addr"]), strOf(status["controller_url"]))
		return err
	})
	return exit
}

// agentCLINodes 列出节点表。`node list` 与 `nodes` 等价；`node info <name>` 过滤单行。
func agentCLINodes(verb string, rest []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	var nodes []map[string]any
	exit, err := client.Do(context.Background(), http.MethodGet, "/local/api/agent/nodes", nil, &nodes)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	name := ""
	if verb == "node" && len(rest) > 0 && rest[0] != "list" {
		name = rest[0]
	}
	if name != "" {
		filtered := make([]map[string]any, 0, 1)
		for _, node := range nodes {
			if strOf(node["name"]) == name {
				filtered = append(filtered, node)
			}
		}
		nodes = filtered
	}
	printCLIOutput(stdout, !agentCLIWantsJSON, nodes, func(w io.Writer) error {
		if len(nodes) == 0 {
			_, err := fmt.Fprintln(w, "no nodes")
			return err
		}
		if _, err := fmt.Fprintln(w, "NAME\tROLE\tREMOTE\tURL"); err != nil {
			return err
		}
		for _, node := range nodes {
			remote := ""
			if strOf(node["remote"]) == "true" || node["remote"] == true {
				remote = "yes"
			}
			url := strOf(node["url"])
			if url == "" {
				url = strOf(node["relayUrl"])
			}
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
				strOf(node["name"]), strOf(node["role"]), remote, url); err != nil {
				return err
			}
		}
		return nil
	})
	return exit
}

// agentCLIRoots 列出项目根。写动作（add/remove）留给后续任务，这里只读。
func agentCLIRoots(verb string, rest []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	var roots []map[string]any
	exit, err := client.Do(context.Background(), http.MethodGet, "/local/api/agent/roots", nil, &roots)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	_ = verb
	_ = rest
	printCLIOutput(stdout, !agentCLIWantsJSON, roots, func(w io.Writer) error {
		if len(roots) == 0 {
			_, err := fmt.Fprintln(w, "no roots")
			return err
		}
		if _, err := fmt.Fprintln(w, "ID\tNAME\tPATH"); err != nil {
			return err
		}
		for _, root := range roots {
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n",
				strOf(root["id"]), strOf(root["name"]), strOf(root["root_path"])); err != nil {
				return err
			}
		}
		return nil
	})
	return exit
}

// agentCLISkill 处理内嵌 Skill 的本地读取：list / show <name>。
// 不经网关——内容编在二进制里，守护进程停没停服都能读。
func agentCLISkill(rest []string, stdout, stderr io.Writer) int {
	if len(rest) == 0 {
		return agentCLIExitWithError(stderr, errors.New("usage: mindfs skill list|show <name>"))
	}
	switch rest[0] {
	case "list":
		return agentCLISkillList(stdout, stderr)
	case "show":
		if len(rest) < 2 {
			return agentCLIExitWithError(stderr, errors.New("usage: mindfs skill show <name>"))
		}
		body, err := agentskills.Get(rest[1])
		if err != nil {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("%w (try `mindfs skill list`)", err)})
		}
		_, _ = io.WriteString(stdout, body)
		return exitOK
	default:
		return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("unknown skill subcommand %q (want list|show)", rest[0])})
	}
}

// agentUsageError 标记「用法错误」：无论包装成什么，退出码固定 2。
type agentUsageError struct {
	err error
}

func (e *agentUsageError) Error() string { return e.err.Error() }
func (e *agentUsageError) Unwrap() error { return e.err }

func agentCLISkillList(stdout, stderr io.Writer) int {
	skills := agentskills.List()
	if agentCLIWantsJSON {
		printCLIOutput(stdout, false, skills, nil)
		return exitOK
	}
	if len(skills) == 0 {
		_, _ = fmt.Fprintln(stdout, "no skills")
		return exitOK
	}
	for _, skill := range skills {
		_, _ = fmt.Fprintf(stdout, "%s\t%s\n", skill.Name, skill.Description)
	}
	return exitOK
}

// strOf 把 JSON 解出来的任意标量折成字符串（nil / bool / float / string）。
func strOf(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case bool:
		if value {
			return "true"
		}
		return "false"
	case float64:
		return strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%v", value), ".000000"), ".0")
	default:
		return fmt.Sprintf("%v", value)
	}
}

// agentCLIUnknownRoot 防御：位置参数被当成 rootid 时不该落进 CLI 域。
// splitAgentCLIVerb 已挡掉，这个常量只为让 flag 导入有真实用途。
var _ = flag.ContinueOnError
