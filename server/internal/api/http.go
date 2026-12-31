package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/channels/feishu"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/dispatchjob"
	"mindfs/server/internal/githubimport"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/preferences"

	"github.com/go-chi/chi/v5"
)

// HTTPHandler provides REST endpoints for health, tree, file, and action.
type HTTPHandler struct {
	ApprovalPrimaryURL string // 服务启动配置，不从用户节点列表推导
	AppContext         *AppContext
	StaticDir          string
	// StaticDirProvider 让「当前该用哪一版前端」在运行期可变：边缘把主节点的
	// 构建产物镜像到本机后切换指针，不需要重启进程。返回空 = 用 StaticDir。
	// StaticDir 仍是**安装目录**（本机自己那份构建），/api/control-sync/ui/* 只认它。
	StaticDirProvider func() string
	Version           string
	// NodeRole 决定这台机器提不提供控制面/前端。零值 "" 视为 RoleController
	// —— 默认必须等于改造前的行为，否则升级不改配置就坏。
	NodeRole nodeinfo.Role
	// NodeID/NodeName 是本机身份，/api/node-info 原样回给前端。
	// NodeID 参与 scope 键：空值只在老进程里出现，归一成 home/主控由上层保证。
	NodeID   string
	NodeName string
	// DispatchJobs 是跨节点派发的目标端 job store；nil 表示本节点不承载执行面。
	DispatchJobs *dispatchjob.Service
	// DispatchRemoteEnabled 是 dispatch.remote.enabled；关闭时执行端点按 404 处理。
	DispatchRemoteEnabled bool
	// DispatchNodeToken 是节点链路令牌，只来自配置文件，永不写入回执或日志。
	DispatchNodeToken string
	// InstanceID 是本机在控制面同步里的稳定身份（control_sync.instance_id）。
	// 只有 edge 有值；主控/worker 为空。/health 会带上它，供前端把 relay 通道
	// 按设备身份并回已有节点行（见 nodes.Store.SetRelay）。
	InstanceID string
	// ControllerID 是本进程的账户级 controller 身份；留空时 transfer 创建回落到 NodeID。
	ControllerID string
	// ControlPlaneTransfers / TransferGuard / ControlSyncRegistry 只在权威主控装配。
	// Guard 跨账户共享，保证降级不能被另一个账户的路由绕开。
	ControlPlaneTransfers ControllerTransferService
	TransferGuard         *ControllerTransferGuard
	ControlSyncRegistry   *controlsync.Registry
	// WindowBlockBudget 覆盖窗口块数预算（0 = 用默认值）。
	// **只为测试与不是「一键关闭」**：真正的关闭是回滚提交；这里给一个可覆写的
	// 入口，是为了让契约测试能在小 fixture 上验证裁剪而不用造 400 块。
	WindowBlockBudget int
	// WorkflowLLM 是 workflow 推荐使用的语言模型客户端。nil 表示没有模型可用，
	// 推荐器退化为「第一个可自动选择的 workflow」；测试与后续接入点通过它注入。
	WorkflowLLM kanban.LLMClient
	// ControlSync 是控制面同步的模式开关。nil = 没启用（端点不注册，保持改造前行为）。
	ControlSync ControlSyncService
	// ControlSyncPush 只在主节点侧存在：接收边缘推送。nil = 未启用。
	ControlSyncPush ControlSyncPusher
	// ControlSyncFeed 只在主节点侧存在：供边缘拉变更流（head / changes）。
	ControlSyncFeed ControlSyncFeed
	// ControlPlaneBindings 只在权威主控上挂接。账户级 controller 归属不允许
	// worker/edge 在本机写，所以 nil 时两个端点都 404；角色检查先于 nil 检查。
	ControlPlaneBindings ControlPlaneBindingService
	// ControlSyncToken 是同步通道的 bearer token。空 = 不注册 /head /changes /push，
	// 因为这些端点能整包读出或改写控制面（含口令 hash），不能沿用「API 不鉴权」。
	ControlSyncToken string
	// ControlSyncConflicts 是冲突卡的查询与裁决。nil = 未启用。
	ControlSyncConflicts ControlSyncConflicts
	// ControlSyncEdges 是主节点侧的边控端名单（自动登记 + 踢人）。
	// nil = 未启用；非 nil 时 requireSyncToken 会顺手登记调用方。
	ControlSyncEdges ControlSyncEdges
	// ControlSyncPair 是边控端的「接到主控端」动作。只有还没配好的边缘会挂它 ——
	// 那时没有 token 可校验，守卫是本机回环（见 handleControlSyncPair）。
	ControlSyncPair ControlSyncPairing
	// ControlSyncPrimary 是主节点侧的状态摘要来源。主节点没有 ModeController
	// （那只是边缘的概念），所以 ControlSync 为空；/status 靠它在主节点上也有答案。
	// 与边缘共用同一路径，返回体里带 role 区分。
	ControlSyncPrimary ControlSyncPrimaryStatus
	// ControlSyncRelay 只有主节点非空：worker/edge 拨进来的隧道与 /relay/<name> 转发。
	// nil = 不注册相关路由，保持改造前行为。
	ControlSyncRelay ControlSyncRelay
	// RelayTokens 是独立的 relay 凭据源（只存 hash）。nil = 只认 legacy ControlSyncToken。
	RelayTokens RelayTokenVerifier
	// EnrollmentTokens 签发/列出/吊销 relay 凭据，只在主节点装配。
	EnrollmentTokens EnrollmentTokenService
	// LocalAdmin 是本机管理面（/local/api/...）。nil = 不注册可用实现，handler 返回 503。
	// 只有进程内装配注入，不经控制面同步、不经 relay 转发。
	LocalAdmin LocalAdmin
	// LocalListenAddr 是本进程实际监听地址，用于本地管理面 Host 校验。
	LocalListenAddr string

	// CallerRegistry 把本机 harness 的 caller token 解析成调用者身份。
	// nil = /local/api/agent 未装配（返回 401/503）。
	CallerRegistry *agentgw.CallerRegistry
	// AgentRouter 是本机网关的跨节点/控制面出口。nil = 相关端点返回 503。
	AgentRouter *agentgw.Router
	// ApprovalCreator 打开 L3 审批卡；nil 时 L3 请求 fail-closed 501。
	// M3 测试注入 fake；M4 Task 13 接 SQLite ApprovalStore。
	ApprovalCreator kanban.ApprovalCreator
	// LocalAgentAuthority 是 1c 共享授权校验器。生产装配必须注入带
	// 1a ProjectMap 与 1b 归属解析器的 Authorizer；依赖缺失时 fail-closed。
	// nil 仅保留给尚未接入的既有单元测试构造。
	LocalAgentAuthority *actionclass.Authorizer
	// AcceptSessionLink checks the receiving account, project and active chat.
	AcceptSessionLink   func(ctx context.Context, from, fromRoot, fromKey, root, key string, binding SessionLinkBinding) bool
	OutgoingSessionLink func(context.Context, actionclass.Request) (SessionLinkBinding, bool)
	ChatProjectRead     func(context.Context, actionclass.Request) (controlsync.ProjectRef, bool)
	ChatProjectMessage  func(context.Context, actionclass.Request) (controlsync.ProjectRef, bool)
	ChatNotRevoked      func(ref controlsync.ProjectRef, account, session, task string) bool
	// ProjectRefs 由服务端按目标节点/根解析项目引用；客户端自报引用不被信任。
	ProjectRefs              ProjectRefResolver
	ProjectPeerStatusRecheck func(context.Context, controlsync.ProjectRef) error
	ProjectRouterPeerRecheck func(context.Context, actionclass.Request) error
	// ProjectSessionReviewRecheck 复核项目主对话向本节点普通会话发起审阅请求
	// 的身份、归属和停止记录，跨项目另验精确目标范围。nil = fail-closed。
	// ProjectSessionReviewDeliver 注入投递实现；nil 时用 AppContext 的真实投递。
	// ProjectSessionReviewReceiptState 注入只读回执探针（已提交请求的送达确认
	// 晋升用，绝不产生新的投递副作用）；nil 时用 AppContext 的真实探针。
	ProjectSessionReviewRecheck     func(context.Context, actionclass.Request) error
	ProjectSessionReviewDeliver     func(ctx context.Context, rootID, sessionKey, taskID string, worker kanban.RunflowNode, requestID, body string) (string, error)
	ProjectSessionReviewReceiptFunc func(ctx context.Context, rootID, sessionKey, requestID string) (string, bool, error)
	// TargetExecutionRecheck 是目标端实际执行前的复核钩子。
	TargetExecutionRecheck func(ctx context.Context, req actionclass.Request) error
	// LifecycleTargetGate 是 Project Router 1c 目标端生产执行闸门：准备/提交
	// 许可、启动前复核、消费一次性许可并统计真实启动次数。nil = fail-closed。
	LifecycleTargetGate *actionclass.TargetGate

	pendingGrants         sync.Map
	LifecyclePrimaryCheck func(context.Context, actionclass.Request, actionclass.GrantRequest, string) error

	// MaxHopDepth 覆盖跨节点 agent 消息的防环跳数上限（CUSTOM(M2)）。
	// 0 = 用 agentgw.DefaultMaxHopDepth；超过 MaxConfiguredHopDepth 时夹紧。
	MaxHopDepth int

	// 同步通道的 nonce 缓存：懒初始化，只有配了 token 的节点才会用到。
	// 单次初始化是为了让 Routes 之外构造的 handler（测试、装配）也共享同一份缓存，
	// 不需要在每个构造点都记得传。
	controlSyncNoncesOnce sync.Once
	controlSyncNonces     *controlsync.NonceCache

	// FeishuRelayToken 是主控代发卡片的共享口令，由 FeishuOptions.RelayToken
	// 注入。刻意不放 AppContext：那会让它按账户复制一份。
	FeishuRelayToken string
	// FeishuNodeID 是本节点的飞书节点名，worker 的 answer 端点用它确认点击
	// 不是把别家的卡片塞到本地任务库。同样只注入一次，不入 AppContext。
	FeishuNodeID string
	// applyFeishuAnswer 是本地动作入口。生产恒走 AppContext.ApplyFeishuAnswer；
	// 测试替换它来断言「同一个 Answer 被原样交付」。
	applyFeishuAnswer func(context.Context, feishu.Answer) error
}

const (
	maxUploadRequestBytes = 64 << 20
	maxUploadMemoryBytes  = 32 << 20
	maxUploadFileCount    = 20
	sessionListPageSize   = 50
	childSessionPageSize  = 20
	childSessionMaxLimit  = 50
	clientIDHeaderName    = "X-MindFS-Client-ID"
)

// maxUploadFileRequestBytes 是文件上传（/api/upload）整个请求体的上限。
// 10g 是为了跟 nginx 的 client_max_body_size 10g 对齐 —— 上游放行多少，后端就
// 收多少，否则超限请求会得到一句没头没脑的 "invalid multipart form"。
// 做成 var 是为了测试里能临时改小（见 http_files_upload_limit_test.go）。
var maxUploadFileRequestBytes int64 = 10 << 30

func (h *HTTPHandler) service() *usecase.Service {
	return &usecase.Service{Registry: h.AppContext}
}

// corsPolicyAllows 是跨源判定的唯一实现：REST 中间件与 WebSocket 升级都走它。
// 两边必须同口径 —— 分开写就会出现「REST 放行、WS 被拒」这种只坏一半的状态，
// 而跨节点时页面在控制节点、WS 打到 worker，Origin 与 Host 必然不同。
func corsPolicyAllows(mode, origin string, isListed func(string) bool) bool {
	if mode == "" {
		mode = "open"
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "open", "auto", "allow_all", "all", "*":
		return origin != ""
	case "allowlist", "whitelist":
		return isListed(origin)
	case "disabled", "off", "closed", "same_origin":
		return false
	default:
		return origin != ""
	}
}

func corsOriginAllowed(prefs *preferences.Store, origin string) bool {
	mode := ""
	if prefs != nil {
		mode = prefs.CORSMode()
	}
	return corsPolicyAllows(mode, origin, func(o string) bool {
		return prefs != nil && prefs.IsCORSOriginAllowed(o)
	})
}

func (h *HTTPHandler) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		emitOrigin := origin
		shouldEmit := corsOriginAllowed(h.AppContext.GetPreferences(), origin)
		if shouldEmit && emitOrigin != "" {
			w.Header().Set("Access-Control-Allow-Origin", emitOrigin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Range, X-MindFS-Client-ID, X-MindFS-Local-CLI-Token, Authorization, X-Requested-With")
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *HTTPHandler) handleSessionRepoint(w http.ResponseWriter, r *http.Request) {
	// path 里的 key 可选：wt-finish 这类脚本手里只有 CLAUDE_CODE_SESSION_ID，
	// 没有 mindfs 的 session key，所以也允许放 agent_session_id 让服务端反查。
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	var req struct {
		RootID         string `json:"root_id"`
		AgentSessionID string `json:"agent_session_id"`
		// TargetPath 是会话搬过去之后干活的那个目录。留空 = 项目主 checkout（改造前唯一的目标）。
		// 会话标题栏菜单的「修改目录」传它；wt-finish 那条收尾路径不传。
		TargetPath string `json:"target_path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	agentSessionID := strings.TrimSpace(req.AgentSessionID)
	if key == "" && agentSessionID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("session key or agent_session_id required"))
		return
	}
	if strings.TrimSpace(req.RootID) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id is required"))
		return
	}
	out, err := h.service().RepointSession(r.Context(), usecase.RepointSessionInput{
		RootID:         strings.TrimSpace(req.RootID),
		Key:            key,
		AgentSessionID: agentSessionID,
		TargetPath:     strings.TrimSpace(req.TargetPath),
	})
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	// 搬完之后前端持有的还是旧会话视图（worktree 标签、agent_session_id），广播一次强制刷新。
	if h.AppContext != nil {
		h.AppContext.GetSessionStreamHub().BroadcastAll(WSResponse{
			Type: "session.repointed",
			Payload: map[string]any{
				"root_id":                   strings.TrimSpace(req.RootID),
				"session_key":               out.SessionKey,
				"agent":                     out.Agent,
				"previous_agent_session_id": out.PreviousAgentSessionID,
				"agent_session_id":          out.AgentSessionID,
			},
		})
	}
	respondJSON(w, http.StatusOK, out)
}

// handleSessionWorktreeGet 返回会话「工作区」面板所需的快照：当前 cwd、仓库里全部
// worktree、每个 worktree 的占用者与可操作性（dirty / merged / mergeable）。
func (h *HTTPHandler) handleSessionWorktreeGet(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root is required"))
		return
	}
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	state, err := h.service().SessionWorktreeState(r.Context(), rootID, key)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, state)
}

// handleSessionWorktreePost 执行新建 / 切换 / 关闭 / 合并 / 物理删除五类动作之一。
//
// 动作内部负责搬 cwd（RepointSession 已自带 meta 广播）；这里只在真的换了转录时
// 补发 session.repointed —— 那个事件让前端把旧会话正文缓存标脏，与 meta 更新职责不同。
func (h *HTTPHandler) handleSessionWorktreePost(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	if rootID == "" || key == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root and session key are required"))
		return
	}
	var req struct {
		Action       string `json:"action"`
		BranchMode   string `json:"branch_mode"`
		Branch       string `json:"branch"`
		TargetPath   string `json:"target_path"`
		SourcePath   string `json:"source_path"`
		TargetBranch string `json:"target_branch"`
		FastForward  bool   `json:"fast_forward"`
		Force        bool   `json:"force"`
		DeleteBranch bool   `json:"delete_branch"`
		RemoveAfter  bool   `json:"remove_after"`
		Confirm      string `json:"confirm"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	state, repointed, err := h.service().ApplySessionWorktreeAction(r.Context(), usecase.SessionWorktreeActionInput{
		RootID:       rootID,
		Key:          key,
		Action:       req.Action,
		BranchMode:   req.BranchMode,
		Branch:       req.Branch,
		TargetPath:   req.TargetPath,
		SourcePath:   req.SourcePath,
		TargetBranch: req.TargetBranch,
		FastForward:  req.FastForward,
		Force:        req.Force,
		DeleteBranch: req.DeleteBranch,
		RemoveAfter:  req.RemoveAfter,
		Confirm:      req.Confirm,
	})
	if err != nil {
		// 合并预检冲突要带文件清单，前端才能渲染「冲突在哪」；退回纯 400 会把它吞掉。
		var actionErr *usecase.WorktreeActionError
		if errors.As(err, &actionErr) {
			respondJSON(w, http.StatusConflict, actionErr)
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if repointed.SessionKey != "" && h.AppContext != nil {
		h.AppContext.GetSessionStreamHub().BroadcastAll(WSResponse{
			Type: "session.repointed",
			Payload: map[string]any{
				"root_id":                   rootID,
				"session_key":               repointed.SessionKey,
				"agent":                     repointed.Agent,
				"previous_agent_session_id": repointed.PreviousAgentSessionID,
				"agent_session_id":          repointed.AgentSessionID,
			},
		})
	}
	respondJSON(w, http.StatusOK, map[string]any{"state": state, "repointed": repointed})
}

func (h *HTTPHandler) handleAgentsList(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetProber() == nil {
		log.Printf("[http] agents.list.short_circuit returning_empty_response")
		respondJSONConditional(w, r, map[string]any{
			"agents": []map[string]any{},
			"shells": []map[string]any{},
		})
		return
	}
	statuses := h.AppContext.GetProber().GetInstalledStatuses()
	if r.URL.Query().Get("all") == "1" {
		statuses = h.AppContext.GetProber().GetConfiguredStatuses()
	}
	if prefs := h.AppContext.GetPreferences(); prefs != nil {
		statuses = prefs.ApplyAgentDefaults(statuses)
	}
	statuses = applyAgentAPIProviderCapabilities(statuses)
	if prober := h.AppContext.GetProber(); prober != nil {
		// 模型表是探测快照；首次探测赶上网关抖动会一直显示空模型，这里补探。
		for _, status := range statuses {
			prober.RefreshModelsIfEmpty(status.Name)
		}
	}
	shells := []agent.ShellStatus{}
	if pool := h.AppContext.GetAgentPool(); pool != nil {
		shells = pool.AvailableShells()
	}
	respondJSONConditional(w, r, map[string]any{
		"agents": statuses,
		"shells": shells,
	})
}

func (h *HTTPHandler) handleAppUpdateGet(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetUpdateService() == nil {
		respondJSON(w, http.StatusOK, map[string]any{
			"status": "idle",
		})
		return
	}
	respondJSON(w, http.StatusOK, h.AppContext.GetUpdateService().GetStatus())
}

func (h *HTTPHandler) handleAppUpdatePost(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetUpdateService() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("update service not configured"))
		return
	}
	if err := h.AppContext.GetUpdateService().TriggerUpdate(r.Context()); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	respondJSON(w, http.StatusOK, h.AppContext.GetUpdateService().GetStatus())
}

func (h *HTTPHandler) handleLocalDirs(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	out, err := h.service().ListLocalDirs(r.Context(), usecase.ListLocalDirsInput{
		Path: path,
	})
	if err != nil {
		status := http.StatusBadRequest
		if os.IsNotExist(err) {
			status = http.StatusNotFound
		}
		respondError(w, status, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (h *HTTPHandler) handleGitHubImportStart(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetGitHubImportService() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("github import service not configured"))
		return
	}
	var req struct {
		URL        string `json:"url"`
		ParentPath string `json:"parent_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	status, err := h.AppContext.GetGitHubImportService().Start(r.Context(), githubimport.StartInput{
		URL:        req.URL,
		ParentPath: req.ParentPath,
	})
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{
		"task_id": status.TaskID,
		"status":  "accepted",
	})
}
