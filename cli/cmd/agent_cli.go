package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"mindfs/internal/sessionipc"
	"mindfs/server/app"
)

// Meta-Harness CLI 的共享回环客户端与全局契约（设计 §5.1 / §5.4）：
//   - 基址解析顺序：--addr（仅只读排障）→ MINDFS_ADDR → local-cli-tokens.json 端点 → 127.0.0.1:7331（令牌不发网络头）；
//   - 已移除 X-MindFS-Local-CLI-Token 鉴权：localToken 只为旧构造/兼容保留，不发网络头；
//   - 受管会话优先使用宿主通道；其余调用保留兼容身份路径。
//   - 退出码是稳定契约：0 成功 / 1 运行时 / 2 用法 / 10 worker 软闸 /
//     11 已升级 Router / 12 已建审批卡 / 13 拒绝·fail-closed·CAS 过期·超时。

const (
	localCLIHeaderName    = "X-MindFS-Local-CLI-Token"
	callerTokenHeaderName = "X-MindFS-Caller-Token"
	cliDefaultAddr        = "127.0.0.1:7331"
)

const (
	exitOK            = 0
	exitRuntime       = 1
	exitUsage         = 2
	exitWorkerConfirm = 10
	exitEscalated     = 11
	exitApprovalPend  = 12
	exitDenied        = 13
)

type agentCLIGlobals struct {
	node        string
	root        string
	user        string
	operator    string
	callerToken string
	addr        string
	jsonSet     bool
	jsonVal     bool
	confirm     bool
	reason      string
}

// agentCLIClient 是打本机 /local/api/agent/* 网关的瘦客户端。
// 后续 session / task / workflow / schedule 子命令都复用它。
type agentCLIClient struct {
	operator, password string
	baseURL            string
	localToken         string
	callerToken        string
	node               string
	root               string
	user               string
	wantsJSON          bool
	directAddr         bool
	confirm            bool
	reason             string
	http               *http.Client
}

type agentGatewayError struct {
	Status     int
	Action     string
	Code       string
	Message    string
	ExitCode   int
	EventID    string
	ApprovalID string
	Issues     json.RawMessage
	Body       json.RawMessage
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
	if len(e.Issues) > 0 && string(e.Issues) != "null" {
		parts = append(parts, "issues="+string(e.Issues))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("gateway returned %d", e.Status)
	}
	return strings.Join(parts, "; ")
}

type agentUsageError struct {
	err error
}

func (e *agentUsageError) Error() string { return e.err.Error() }
func (e *agentUsageError) Unwrap() error { return e.err }

// agentExitError 让 entry 侧拿到非 1 的稳定退出码（10/11/12/13）；
// 错误文本在命令层已经打到 stderr，这里只承载退出码。
type agentExitError struct {
	code int
}

func (e *agentExitError) Error() string {
	return fmt.Sprintf("exit code %d", e.code)
}

// ExitCodeOf 给 entry 用：从 error 里取稳定退出码，取不到就是 1。
func ExitCodeOf(err error) int {
	if err == nil {
		return exitOK
	}
	var exitErr *agentExitError
	if errors.As(err, &exitErr) {
		return exitErr.code
	}
	return exitCodeForError(err)
}

func newAgentCLIClient(addrOverride, localToken, callerToken string, tty bool, globals agentCLIGlobals) (*agentCLIClient, error) {
	if addr, managed := os.LookupEnv(sessionipc.Env); managed {
		if globals.addr != "" || globals.operator != "" || globals.callerToken != "" || callerToken != "" {
			return nil, &agentUsageError{err: errors.New("managed session uses its own channel; omit --addr, --caller-token and --operator-stdin")}
		}
		client, err := sessionipc.Client(addr)
		if err != nil {
			return nil, err
		}
		return &agentCLIClient{baseURL: "http://localhost", node: strings.TrimSpace(globals.node), root: strings.TrimSpace(globals.root), user: strings.TrimSpace(globals.user),
			wantsJSON: globals.jsonVal || (!globals.jsonSet && !tty), confirm: globals.confirm, reason: strings.TrimSpace(globals.reason), http: client}, nil
	}
	directAddr := strings.TrimSpace(globals.addr) != ""
	explicitAddr := strings.TrimSpace(globals.addr)
	if explicitAddr == "" {
		explicitAddr = strings.TrimSpace(addrOverride)
	}
	base, err := resolveAgentCLIAddr(explicitAddr)
	if err != nil {
		return nil, err
	}
	// 旧客户端只读取回环端点，兼容字段 localToken 不发送。
	if !directAddr {
		if base == "" {
			if ep, epErr := app.ReadLocalCLIEndpoint(""); epErr == nil {
				base = agentCLIBaseURL(ep)
				if localToken == "" {
					localToken = strings.TrimSpace(ep.Token)
				}
			}
		} else if localToken == "" {
			if ep, epErr := app.ReadLocalCLIEndpoint(base); epErr == nil {
				localToken = strings.TrimSpace(ep.Token)
			} else if ep, epErr := app.ReadLocalCLIEndpoint(""); epErr == nil {
				localToken = strings.TrimSpace(ep.Token)
			}
		}
	}
	if base == "" {
		base = "http://" + cliDefaultAddr
	}
	if tok := strings.TrimSpace(globals.callerToken); tok != "" {
		callerToken = tok
	}
	if callerToken == "" {
		callerToken = strings.TrimSpace(os.Getenv("MINDFS_CALLER_TOKEN"))
	}
	wantsJSON := !tty
	if globals.jsonSet {
		wantsJSON = globals.jsonVal
	}
	return &agentCLIClient{
		baseURL:     strings.TrimRight(base, "/"),
		localToken:  strings.TrimSpace(localToken),
		callerToken: strings.TrimSpace(callerToken),
		node:        strings.TrimSpace(globals.node),
		root:        strings.TrimSpace(globals.root),
		user:        strings.TrimSpace(globals.user),
		wantsJSON:   wantsJSON,
		directAddr:  directAddr,
		confirm:     globals.confirm,
		reason:      strings.TrimSpace(globals.reason),
		// 超时只覆盖单次 HTTP 往返：dispatch 这类长任务改为 202 回执 + 20s
		// 分片轮询，单次请求远低于 60s；同步端点也借此在守护进程卡死时兜底。
		http: &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func resolveAgentCLIAddr(addrOverride string) (string, error) {
	if addr := strings.TrimSpace(addrOverride); addr != "" {
		return normalizeAgentCLIBase(addr)
	}
	if addr := strings.TrimSpace(os.Getenv("MINDFS_ADDR")); addr != "" {
		return normalizeAgentCLIBase(addr)
	}
	return "", nil
}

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

func agentCLIBaseURL(ep app.LocalCLIEndpoint) string {
	scheme := "http"
	if ep.TLS {
		scheme = "https"
	}
	prefix := strings.Trim(strings.TrimSpace(ep.Prefix), "/")
	if prefix == "" {
		return scheme + "://" + strings.TrimRight(ep.Addr, "/")
	}
	return scheme + "://" + strings.TrimRight(ep.Addr, "/") + "/" + prefix
}

func agentCLIIsTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil || (fi.Mode()&os.ModeCharDevice) == 0 {
		return false
	}
	fi, err = os.Stdout.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

// Do 发一次网关请求并把 JSON 响应解进 out（可为 nil）。
// 返回值是稳定退出码：0 成功；非 0 时 err 非空。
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
	fullURL := c.requestURL(path)
	if method != http.MethodGet && (c.confirm || c.reason != "") {
		if u, uErr := url.Parse(fullURL); uErr == nil && appendGovernanceQuery(u, c.confirm, c.reason) {
			fullURL = u.String()
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return exitRuntime, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil || method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.callerToken != "" && !c.directAddr {
		req.Header.Set(callerTokenHeaderName, c.callerToken)
	}
	if method != http.MethodGet {
		req.Header.Set("X-MindFS-Local", "1")
	}
	client := c.http
	if c.operator != "" {
		req.SetBasicAuth(c.operator, c.password)
		local := *client
		local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &local
	}
	resp, err := client.Do(req)
	if err != nil {
		return exitRuntime, fmt.Errorf("connect %s: %w", c.baseURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return exitRuntime, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		gwErr := gatewayErrorFrom(resp.StatusCode, raw)
		return exitCodeForError(gwErr), gwErr
	}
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

func (c *agentCLIClient) requestURL(path string) string {
	full := c.baseURL + path
	if c.user == "" {
		return full
	}
	u, err := url.Parse(full)
	if err != nil {
		return full
	}
	q := u.Query()
	if q.Get("user") == "" {
		q.Set("user", c.user)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// appendGovernanceQuery 给非 GET 请求附带治理参数：--confirm → confirm=1，
// --reason → reason=<escaped>；URL 已带同名参数时不覆盖。网关会剥掉它们再转发下游。
func appendGovernanceQuery(u *url.URL, confirm bool, reason string) bool {
	q := u.Query()
	changed := false
	if confirm && q.Get("confirm") == "" {
		q.Set("confirm", "1")
		changed = true
	}
	if reason != "" && q.Get("reason") == "" {
		q.Set("reason", reason)
		changed = true
	}
	if changed {
		u.RawQuery = q.Encode()
	}
	return changed
}

func wrapCallerTokenHint(err error) error {
	var gw *agentGatewayError
	if errors.As(err, &gw) && gw.Status == http.StatusUnauthorized && gw.Action == "" && gw.Code == "" &&
		strings.Contains(gw.Message, "caller_token_expired") {
		return fmt.Errorf("%s (use the latest session runtime block after a regular message; /compact does not refresh it)", gw.Message)
	}
	return err
}

// printCLIOutput 是 Tasks 8/11/15b 共用的输出契约：
// tableMode 为 true 且 tableFn 非空走人类表格；否则打紧凑 JSON。
func printCLIOutput(stdout io.Writer, tableMode bool, data any, tableFn func(io.Writer) error) {
	if tableFn != nil && tableMode {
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

func agentCLIExitWithError(stderr io.Writer, err error) int {
	if err == nil {
		return exitOK
	}
	_, _ = fmt.Fprintln(stderr, "error:", err.Error())
	return exitCodeForError(err)
}

// printGovernanceHint 对治理类 action_status 打明确指引（设计 5.4）：
// warn_confirm 打重试指引；escalated 打 event_id 与 fire-and-yield 收口提醒；
// pending_approval 打 approval_id；fail_closed 打拒绝原因。其他错误不打。
func printGovernanceHint(stderr io.Writer, err error) {
	var gw *agentGatewayError
	if !errors.As(err, &gw) || gw.Action == "" {
		return
	}
	switch gw.Action {
	case "warn_confirm":
		_, _ = fmt.Fprintln(stderr, "hint: worker 写操作需带 --confirm --reason <原因>；确需推进请重试，否则用 mindfs task escalate 交 Router 决定")
	case "escalated":
		_, _ = fmt.Fprintf(stderr, "escalated: event_id=%s — fire-and-yield：立即结束本回合交还 Router，不要轮询结果、不要重发或绕过\n", gw.EventID)
	case "pending_approval":
		_, _ = fmt.Fprintf(stderr, "approval: approval_id=%s（L3 审批卡已创建，等待用户裁决后才执行）\n", gw.ApprovalID)
	case "fail_closed":
		_, _ = fmt.Fprintf(stderr, "denied: %s\n", firstNonEmpty(gw.Message, gw.Code, "action denied"))
	}
}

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

func intOf(v any) int {
	switch value := v.(type) {
	case float64:
		return int(value)
	case int:
		return value
	case int64:
		return int(value)
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(value, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// readOperator only accepts an explicit password pipe for the local gateway.
func (c *agentCLIClient) readOperator(name string, r io.Reader) error {
	u, err := url.Parse(c.baseURL)
	if err != nil || u.User != nil || !net.ParseIP(u.Hostname()).IsLoopback() || c.directAddr || c.callerToken != "" || strings.TrimSpace(os.Getenv("MINDFS_CALLER_TOKEN")) != "" {
		return errors.New("operator authentication requires an unmanaged local gateway")
	}
	if strings.TrimSpace(name) == "" || strings.Contains(name, ":") {
		return errors.New("invalid operator name")
	}
	if f, ok := r.(*os.File); ok {
		info, err := f.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return errors.New("pipe the operator password on stdin")
		}
	}
	data, err := io.ReadAll(io.LimitReader(r, 4097))
	if err != nil {
		return err
	}
	pass := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if len(data) > 4096 || pass == "" || strings.ContainsAny(pass, "\r\n") {
		return errors.New("expected one operator password line")
	}
	c.operator, c.password = name, pass
	return nil
}

func splitLongFlagKV(arg string) (string, string, bool) {
	for _, key := range []string{"--node", "--root", "--user", "--operator-stdin", "--caller-token", "--addr", "--reason"} {
		if strings.HasPrefix(arg, key+"=") {
			return key, arg[len(key)+1:], true
		}
	}
	return "", "", false
}

func setAgentCLIGlobal(g *agentCLIGlobals, key, val string) {
	switch key {
	case "--node":
		g.node = val
	case "--root":
		g.root = val
	case "--user":
		g.user = val
	case "--operator-stdin":
		g.operator = val
	case "--caller-token":
		g.callerToken = val
	case "--addr":
		g.addr = val
	case "--reason":
		g.reason = val
	}
}
