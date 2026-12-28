package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"mindfs/internal/profile"
)

// 本地管理面（/local/api/...）只服务于「就在这台机器上」的桌面壳 / 本机运维，
// 不是给节点表或 relay 用的接口。它与 /api 的区别只有一条：信任边界是本机回环，
// 因此不能复用 deploy.PrefixedPath 的对外前缀 —— 前端控制面请求会带前缀，
// 而这里的调用方（桌面壳、脚本）直连本机监听地址。
//
// 安全模型（四层，缺一不可）：
//  1. RemoteAddr 必须是回环地址（反代会让它看起来是回环，但那类部署要由运维收口）；
//  2. Host 必须是 localhost / 回环 IP / 本机监听地址，挡住 DNS rebinding；
//  3. 写请求必须带 X-MindFS-Local: 1，挡住普通 HTML 表单与简单请求；
//  4. 写请求的 Sec-Fetch-Site / Origin / Content-Type 必须同源，挡住跨站 JSON 提交。
//
// relay 转发入口会额外拒绝 local/ 前缀（见 relay.go）：relay 隧道上的 worker 看到
// 的回环 RemoteAddr 与 Host 都可被主控改写，不能让本地管理面经 relay 到达 worker。

// LocalAdmin 是本机管理动作的抽象。实现位于 server/app；nil 表示该构建/节点
// 不提供本地管理面（handler 返回 503）。
type LocalAdmin interface {
	Status(ctx context.Context) (LocalStatus, error)
	ListProfiles(ctx context.Context) ([]profile.Profile, error)
	ValidateProfile(ctx context.Context, name string) error
	ActivateProfile(ctx context.Context, name string, force, restart bool) (LocalActivateResult, error)
	Restart(ctx context.Context, reason string) (LocalRestartResult, error)
	AcceptTransfer(ctx context.Context, req LocalTransferAcceptRequest) (LocalTransferAcceptResult, error)
}

// LocalStatus 是 GET /local/api/status 的响应体。
type LocalStatus struct {
	Profile       LocalProfileStatus `json:"profile"`
	State         profile.State      `json:"state"`
	Role          string             `json:"role"`
	LegacyRole    string             `json:"legacy_role,omitempty"`
	Version       string             `json:"version"`
	Addr          string             `json:"addr"`
	Busy          bool               `json:"busy"`
	Restart       LocalRestartInfo   `json:"restart"`
	ControllerURL string             `json:"controller_url,omitempty"`
}

// LocalProfileStatus 是当前运行实例的身份与目录，均来自启动时解析一次的 Selection，
// 不重新跟随 active 指针（否则运行中切 profile 会得到半新半旧的视图）。
type LocalProfileStatus struct {
	Name       string `json:"name"`
	Source     string `json:"source"`
	Explicit   bool   `json:"explicit"`
	ConfigPath string `json:"config_path"`
	StateDir   string `json:"state_dir"`
	TokenDir   string `json:"token_dir"`
}

// LocalRestartInfo 只描述策略，不触发动作。
type LocalRestartInfo struct {
	Strategy       string `json:"strategy"`
	RequiresManual bool   `json:"requires_manual"`
}

// LocalActivateResult 是激活接口的响应。Restarting=false 且 RequiresManual=true
// 表示指针已切换，但需要人工重启才生效。
type LocalActivateResult struct {
	Name             string `json:"name"`
	RestartRequested bool   `json:"restart_requested"`
	Restarting       bool   `json:"restarting"`
	RestartStrategy  string `json:"restart_strategy,omitempty"`
	RequiresManual   bool   `json:"requires_manual"`
}

// LocalRestartResult 是重启接口的响应。
type LocalRestartResult struct {
	Restarting      bool   `json:"restarting"`
	RestartStrategy string `json:"restart_strategy,omitempty"`
	RequiresManual  bool   `json:"requires_manual"`
}

// LocalTransferAcceptRequest 是目标端接管主控的本地请求。它只能由回环管理面
// 发起；旧主控地址与 transfer id 指向的外部 HTTP 调用由 app 层执行。
type LocalTransferAcceptRequest struct {
	ControllerURL string `json:"controller_url"`
	TransferID    string `json:"transfer_id"`
	Profile       string `json:"profile,omitempty"`
	WaitSeconds   int    `json:"wait_seconds,omitempty"`
	Force         bool   `json:"force,omitempty"`
}

type LocalTransferAcceptResult struct {
	TransferID      string `json:"transfer_id"`
	Profile         string `json:"profile"`
	State           string `json:"state"`
	Generation      int64  `json:"generation"`
	HeadRev         int64  `json:"head_rev"`
	Restarting      bool   `json:"restarting"`
	RestartStrategy string `json:"restart_strategy,omitempty"`
	RequiresManual  bool   `json:"requires_manual"`
}

// 本地管理面的语义错误。app 层返回这些 sentinel，handler 统一映射状态码；
// 其余错误一律 500，避免把文件权限、磁盘错误伪装成客户端问题。
var (
	ErrLocalProfileNotFound   = errors.New("profile not found")
	ErrLocalProfileInvalid    = errors.New("profile invalid")
	ErrLocalProfileExplicit   = errors.New("explicit -config cannot be switched at runtime")
	ErrLocalBusy              = errors.New("node is busy")
	ErrLocalManualRestart     = errors.New("manual restart required")
	ErrLocalTransferInvalid   = errors.New("transfer request invalid")
	ErrLocalTransferBusy      = errors.New("transfer cannot proceed on this node")
	ErrLocalTransferRetryable = errors.New("transfer state unknown; staging kept, retry is safe")
)

const (
	localHeaderName  = "X-MindFS-Local"
	localHeaderValue = "1"
	localMaxBody     = 1 << 20
)

func (h *HTTPHandler) registerLocalRoutes(r chi.Router) {
	r.Route("/local/api", func(r chi.Router) {
		r.Get("/status", h.handleLocalStatus)
		r.Get("/profiles", h.handleLocalProfiles)
		r.Post("/profiles/{name}/validate", h.handleLocalValidate)
		r.Post("/profiles/activate", h.handleLocalActivate)
		r.Post("/restart", h.handleLocalRestart)
		r.Post("/transfer/accept", h.handleLocalTransferAccept)
		r.Route("/agent", func(r chi.Router) {
			r.Get("/whoami", h.handleLocalAgentWhoami)
			r.Get("/status", h.handleLocalAgentStatus)
			r.Get("/nodes", h.handleLocalAgentNodes)
			r.Get("/nodes/online", h.handleLocalNodeOnline)
			r.Post("/nodes/register", h.handleLocalNodeRegister)
			r.Post("/nodes/set-url", h.handleLocalNodeSetURL)
			r.Post("/nodes/issue-token", h.handleLocalNodeIssueToken)
			r.Get("/roots", h.handleLocalAgentRoots)
			r.Post("/roots", h.handleLocalAgentRoots)
			r.Delete("/roots", h.handleLocalAgentRoots)
			r.HandleFunc("/sessions", h.handleLocalAgentSessions)
			r.HandleFunc("/sessions/*", h.handleLocalAgentSessions)
			r.Get("/project", h.handleLocalProjectStatus)
			r.Post("/project/select", h.handleLocalProjectSelect)
			r.Post("/project/tasks", h.handleLocalProjectTask)
			r.Post("/project/renew-read", h.handleLocalProjectRenew)
			r.Post("/project/renew-task", h.handleLocalProjectRenew)
			r.Get("/project/task-preflight", h.handleLocalProjectTaskPreflight)
			r.Post("/project/takeover-task", h.handleLocalProjectTakeover)
			r.Post("/project-session-review/reply", h.handleProjectSessionReviewReply)
			r.HandleFunc("/tasks", h.handleLocalAgentTasks)
			r.HandleFunc("/tasks/*", h.handleLocalAgentTasks)
			r.HandleFunc("/workflows", h.handleLocalAgentWorkflows)
			r.HandleFunc("/workflows/*", h.handleLocalAgentWorkflows)
			r.HandleFunc("/schedules", h.handleLocalAgentSchedules)
			r.HandleFunc("/schedules/*", h.handleLocalAgentSchedules)
			r.HandleFunc("/approvals", h.handleLocalAgentApprovals)
			r.HandleFunc("/approvals/*", h.handleLocalAgentApprovals)
			r.Post("/dispatch", h.handleLocalAgentDispatch)
			r.Get("/dispatch", h.handleLocalAgentDispatchPoll)
		})
	})
}

func (h *HTTPHandler) handleLocalStatus(w http.ResponseWriter, r *http.Request) {
	if !h.localGuard(w, r, false) {
		return
	}
	if h.LocalAdmin == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("local admin not available on this node"))
		return
	}
	status, err := h.LocalAdmin.Status(r.Context())
	if err != nil {
		h.writeLocalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, status)
}

func (h *HTTPHandler) handleLocalProfiles(w http.ResponseWriter, r *http.Request) {
	if !h.localGuard(w, r, false) {
		return
	}
	if h.LocalAdmin == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("local admin not available on this node"))
		return
	}
	profiles, err := h.LocalAdmin.ListProfiles(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
}

func (h *HTTPHandler) handleLocalValidate(w http.ResponseWriter, r *http.Request) {
	if !h.localGuard(w, r, true) {
		return
	}
	if h.LocalAdmin == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("local admin not available on this node"))
		return
	}
	name := strings.TrimSpace(chi.URLParam(r, "name"))
	if err := h.LocalAdmin.ValidateProfile(r.Context(), name); err != nil {
		h.writeLocalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"name": name, "valid": true})
}

func (h *HTTPHandler) handleLocalActivate(w http.ResponseWriter, r *http.Request) {
	if !h.localGuard(w, r, true) {
		return
	}
	if h.LocalAdmin == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("local admin not available on this node"))
		return
	}
	var body struct {
		Name    string `json:"name"`
		Force   bool   `json:"force"`
		Restart *bool  `json:"restart"`
	}
	if err := decodeLocalJSON(w, r, &body); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	restart := true
	if body.Restart != nil {
		restart = *body.Restart
	}
	result, err := h.LocalAdmin.ActivateProfile(r.Context(), strings.TrimSpace(body.Name), body.Force, restart)
	if err != nil {
		h.writeLocalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

func (h *HTTPHandler) handleLocalRestart(w http.ResponseWriter, r *http.Request) {
	if !h.localGuard(w, r, true) {
		return
	}
	if h.LocalAdmin == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("local admin not available on this node"))
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeLocalJSON(w, r, &body); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	result, err := h.LocalAdmin.Restart(r.Context(), strings.TrimSpace(body.Reason))
	if err != nil {
		h.writeLocalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

func (h *HTTPHandler) handleLocalTransferAccept(w http.ResponseWriter, r *http.Request) {
	if !h.localGuard(w, r, true) {
		return
	}
	if h.LocalAdmin == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("local admin not available on this node"))
		return
	}
	var req LocalTransferAcceptRequest
	if err := decodeLocalJSON(w, r, &req); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	req.ControllerURL = strings.TrimSpace(req.ControllerURL)
	req.TransferID = strings.TrimSpace(req.TransferID)
	if req.ControllerURL == "" || req.TransferID == "" {
		respondError(w, http.StatusBadRequest, ErrLocalTransferInvalid)
		return
	}
	result, err := h.LocalAdmin.AcceptTransfer(r.Context(), req)
	if err != nil {
		h.writeLocalError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

func decodeLocalJSON(w http.ResponseWriter, r *http.Request, out any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, localMaxBody))
	if err := decoder.Decode(out); err != nil {
		return errors.New("invalid JSON body")
	}
	return nil
}

// localGuard 是本地管理面的统一入口校验。write 为 true 时额外检查写请求头。
// 返回 false 时已经写好 403 响应。
func (h *HTTPHandler) localGuard(w http.ResponseWriter, r *http.Request, write bool) bool {
	w.Header().Set("Cache-Control", "no-store")
	// 本机接口不属于跨域 API；即使 /api 的 CORS 中间件为其他端点放行，
	// 也不要让浏览器脚本读到这里的状态。
	for _, key := range []string{
		"Access-Control-Allow-Origin",
		"Access-Control-Allow-Credentials",
		"Access-Control-Allow-Methods",
		"Access-Control-Allow-Headers",
	} {
		w.Header().Del(key)
	}
	if _, bound := sessionCaller(r); !isDirectLoopbackRequest(r) && (!bound || hasForwardedHeaders(r)) {
		respondError(w, http.StatusForbidden, errors.New("local admin is only available from loopback"))
		return false
	}
	if !h.localHostAllowed(r.Host) {
		respondError(w, http.StatusForbidden, errors.New("host not allowed for local admin"))
		return false
	}
	if !write {
		return true
	}
	if r.Header.Get(localHeaderName) != localHeaderValue {
		respondError(w, http.StatusForbidden, errors.New("missing X-MindFS-Local header"))
		return false
	}
	if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site != "" &&
		site != "same-origin" && site != "none" {
		respondError(w, http.StatusForbidden, errors.New("cross-site request rejected"))
		return false
	}
	if !h.localOriginAllowed(r) {
		respondError(w, http.StatusForbidden, errors.New("cross-origin request rejected"))
		return false
	}
	if ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))); !strings.HasPrefix(ct, "application/json") {
		respondError(w, http.StatusForbidden, errors.New("content-type must be application/json"))
		return false
	}
	return true
}

// localHostAllowed 对照 Host 与「本机身份」：localhost、任意回环 IP、本机监听地址。
// 用监听地址里的主机名而不是端口，允许桌面壳用配置的地址访问。
func (h *HTTPHandler) localHostAllowed(hostport string) bool {
	host := hostOnly(hostport)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") || isLoopbackHost(host) {
		return true
	}
	listen := hostOnly(h.LocalListenAddr)
	if listen == "" || listen == "0.0.0.0" || listen == "::" {
		return false
	}
	return strings.EqualFold(listen, host)
}

func (h *HTTPHandler) localOriginAllowed(r *http.Request) bool {
	raw := strings.TrimSpace(r.Header.Get("Origin"))
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if !strings.EqualFold(u.Hostname(), "localhost") && !isLoopbackHost(u.Hostname()) {
		return false
	}
	reqHost, reqPort := splitHostPortLoose(r.Host)
	originHost, originPort := splitHostPortLoose(u.Host)
	if !strings.EqualFold(reqHost, originHost) {
		return false
	}
	return reqPort == "" || originPort == "" || reqPort == originPort
}

func (h *HTTPHandler) writeLocalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrLocalProfileNotFound), errors.Is(err, ErrLocalProfileInvalid):
		respondError(w, http.StatusUnprocessableEntity, err)
	case errors.Is(err, ErrLocalProfileExplicit), errors.Is(err, ErrLocalBusy), errors.Is(err, ErrLocalManualRestart),
		errors.Is(err, ErrLocalTransferBusy), errors.Is(err, ErrLocalTransferRetryable):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, ErrLocalTransferInvalid):
		respondError(w, http.StatusBadRequest, err)
	default:
		respondError(w, http.StatusInternalServerError, err)
	}
}

func hostOnly(hostport string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(hostport))
	if err != nil {
		host = strings.TrimSpace(hostport)
	}
	return strings.Trim(strings.TrimSpace(host), "[]")
}

func splitHostPortLoose(hostport string) (string, string) {
	hostport = strings.TrimSpace(hostport)
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return strings.Trim(hostport, "[]"), ""
	}
	return strings.Trim(host, "[]"), port
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
