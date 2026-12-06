package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"mindfs/server/app"
)

// Meta-Harness CLI 的共享回环客户端与全局契约（设计 §5.1 / §5.4）：
//   - 基址解析顺序：--addr（仅只读排障）→ MINDFS_ADDR → local-cli-tokens.json → 127.0.0.1:7331；
//   - 所有本机网关请求都带 X-MindFS-Local-CLI-Token，即使 MINDFS_ADDR 已设置也会按地址读令牌；
//   - 退出码是稳定契约：0 成功 / 1 运行时 / 2 用法 / 10 worker 软闸 /
//     11 已升级 Router / 12 已建审批卡 / 13 拒绝·fail-closed·CAS 过期·超时。

const (
	localCLIHeaderName    = "X-MindFS-Local-CLI-Token"
	callerTokenHeaderName = "X-MindFS-Caller-Token"
	cliTTYHeaderName      = "X-MindFS-CLI-TTY"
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
	callerToken string
	addr        string
	jsonSet     bool
	jsonVal     bool
}

// agentCLIClient 是打本机 /local/api/agent/* 网关的瘦客户端。
// 后续 session / task / workflow / schedule / approval 子命令都复用它。
type agentCLIClient struct {
	baseURL     string
	localToken  string
	callerToken string
	node        string
	root        string
	user        string
	tty         bool
	wantsJSON   bool
	directAddr  bool
	http        *http.Client
}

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
	directAddr := strings.TrimSpace(globals.addr) != ""
	explicitAddr := strings.TrimSpace(globals.addr)
	if explicitAddr == "" {
		explicitAddr = strings.TrimSpace(addrOverride)
	}
	base, err := resolveAgentCLIAddr(explicitAddr)
	if err != nil {
		return nil, err
	}
	// 即使 MINDFS_ADDR 已设置（受管 harness 恒如此），只要未显式传只读 --addr，
	// 就必须按解析出的回环地址从 local-cli-tokens.json 读取本机 CLI 令牌。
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
		tty:         tty,
		wantsJSON:   wantsJSON,
		directAddr:  directAddr,
		http:        &http.Client{Timeout: 60 * time.Second},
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
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return exitRuntime, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil || method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.localToken != "" && !c.directAddr {
		req.Header.Set(localCLIHeaderName, c.localToken)
	}
	if c.callerToken != "" && !c.directAddr {
		req.Header.Set(callerTokenHeaderName, c.callerToken)
	}
	if method != http.MethodGet {
		req.Header.Set("X-MindFS-Local", "1")
	}
	if c.tty && !c.directAddr {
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

func gatewayErrorFrom(status int, body []byte) error {
	var payload struct {
		Error        string `json:"error"`
		Code         string `json:"code"`
		Message      string `json:"message"`
		ActionStatus string `json:"action_status"`
	}
	_ = json.Unmarshal(body, &payload)

	gw := &agentGatewayError{
		Status:  status,
		Action:  strings.TrimSpace(payload.ActionStatus),
		Code:    strings.TrimSpace(payload.Code),
		Message: strings.TrimSpace(payload.Message),
		Body:    append(json.RawMessage{}, body...),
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

func wrapCallerTokenHint(err error) error {
	var gw *agentGatewayError
	if errors.As(err, &gw) && gw.Status == http.StatusUnauthorized && gw.Action == "" && gw.Code == "" &&
		strings.Contains(gw.Message, "caller_token_expired") {
		return fmt.Errorf("%s (daemon restarted; re-enter the session to get a fresh caller token)", gw.Message)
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
