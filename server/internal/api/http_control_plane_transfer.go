package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"

	"github.com/go-chi/chi/v5"
)

// ControllerTransferService 是交接端点需要的服务面。真实实现来自 controlsync，
// httptest 可以直接注入假实现，不需要起 SQLite 或监听端口。
type ControllerTransferService interface {
	Create(ctx context.Context, req controlsync.TransferCreate) (controlsync.Transfer, error)
	Get(ctx context.Context, id string) (controlsync.Transfer, error)
	ListActive(ctx context.Context) ([]controlsync.Transfer, error)
	Ready(ctx context.Context, id string) (controlsync.Transfer, error)
	Commit(ctx context.Context, id string) (controlsync.Transfer, error)
	Abort(ctx context.Context, id string, reason string) (controlsync.Transfer, error)
	// CanTarget 与 Create 使用同一套目标资格校验，供节点管理展示可用性。
	CanTarget(ctx context.Context, instanceID, role string) (bool, error)
	MarkSnapshot(ctx context.Context, id string, rev int64) (controlsync.Transfer, error)
	IsActiveTarget(ctx context.Context, instanceID string) bool
	Snapshot(ctx context.Context, registry *controlsync.Registry, baseRev int64) (controlsync.ControlPlaneSnapshot, error)
}

// ControllerTransferGuard 是进程级的冻结/降级状态。多个账户的 handler 共享一个
// 实例：commit 之后旧的权威进程不能靠另一个账户的路由绕过降级。
type ControllerTransferGuard struct {
	mu sync.RWMutex

	frozen     bool
	transferID string
	accounts   map[string]bool

	demoted     bool
	demotedID   string
	demotedCtrl string
	demotedInst string

	conflicts map[string]bool
}

func NewControllerTransferGuard() *ControllerTransferGuard {
	return &ControllerTransferGuard{accounts: map[string]bool{}, conflicts: map[string]bool{}}
}

func (g *ControllerTransferGuard) Freeze(id string, accounts []string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.frozen = true
	g.transferID = id
	g.accounts = map[string]bool{}
	for _, account := range accounts {
		g.accounts[account] = true
	}
}

func (g *ControllerTransferGuard) Unfreeze(id string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.transferID != "" && g.transferID != id {
		return
	}
	g.frozen = false
	g.transferID = ""
	g.accounts = map[string]bool{}
}

// BlockAccounts 标记启动 claim 失败的账户：这些账户的权威控制面读写都回 409。
func (g *ControllerTransferGuard) BlockAccounts(accounts []string) {
	if g == nil || len(accounts) == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conflicts == nil {
		g.conflicts = map[string]bool{}
	}
	for _, account := range accounts {
		g.conflicts[account] = true
	}
}

// Demote 一旦置位不可复位：重启进程才算重新成为候选 controller。
func (g *ControllerTransferGuard) Demote(id, controllerID, instanceID string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.demoted = true
	g.demotedID = id
	g.demotedCtrl = controllerID
	g.demotedInst = instanceID
}

type guardState struct {
	frozen      bool
	transferID  string
	accounts    map[string]bool
	demoted     bool
	demotedID   string
	demotedCtrl string
	demotedInst string
	conflicts   map[string]bool
	conflictIDs []string
}

func (g *ControllerTransferGuard) state() guardState {
	g.mu.RLock()
	defer g.mu.RUnlock()
	accounts := make(map[string]bool, len(g.accounts))
	for account := range g.accounts {
		accounts[account] = true
	}
	conflicts := make(map[string]bool, len(g.conflicts))
	var conflictIDs []string
	for account := range g.conflicts {
		conflicts[account] = true
		conflictIDs = append(conflictIDs, account)
	}
	sort.Strings(conflictIDs)
	return guardState{
		frozen: g.frozen, transferID: g.transferID, accounts: accounts,
		demoted: g.demoted, demotedID: g.demotedID,
		demotedCtrl: g.demotedCtrl, demotedInst: g.demotedInst,
		conflicts: conflicts, conflictIDs: conflictIDs,
	}
}

// Demoted 给启动自检与测试读取；不接受外部清除。
func (g *ControllerTransferGuard) Demoted() bool {
	if g == nil {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.demoted
}

func isTransferPath(path string) bool {
	return path == "/api/control-plane/transfer" || strings.HasPrefix(path, "/api/control-plane/transfer/")
}

func isControlSyncPath(path string) bool {
	return path == "/api/control-sync" || strings.HasPrefix(path, "/api/control-sync/")
}

func isControlPlaneWrite(r *http.Request) bool {
	// 只读白名单：未知/自定义方法（COPY 等）按写处理，避免新动词悄悄穿过冻结。
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// Middleware 冻结期间只拦控制面写：读、数据面、/local/* 与 transfer 自身路由继续。
// 降级后连控制面 GET 也拒绝，但数据面与本机管理面照常。
func (g *ControllerTransferGuard) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g == nil {
			next.ServeHTTP(w, r)
			return
		}
		path := r.URL.Path
		if isLocalManagementPath(path) || isLocalCLIPath(r) {
			next.ServeHTTP(w, r)
			return
		}
		if !nodeinfo.IsControlPlane(path) && !isControlSyncPath(path) {
			next.ServeHTTP(w, r)
			return
		}
		st := g.state()
		if st.demoted && !(r.Method == http.MethodGet && isTransferPath(path)) {
			respondJSON(w, http.StatusConflict, map[string]any{
				"error":         "controller_demoted",
				"transfer_id":   st.demotedID,
				"controller_id": st.demotedCtrl,
				"instance_id":   st.demotedInst,
			})
			return
		}
		// 交接路由自身必须可达：启动 claim 冲突正是需要显式 takeover 的场景，
		// 冲突态若把 POST /api/control-plane/transfer 挡住，恢复路径就不存在了。
		if len(st.conflictIDs) > 0 && !isTransferPath(path) {
			write := isControlPlaneWrite(r)
			// 被改对象可能来自路径或全局表，user= 不可信；写一律挡。
			// 复制面的 GET（head/changes）与 bindings 读要放行，否则单账户冲突会
			// 让所有 edge 的复制链断掉。
			replicationRead := isControlSyncPath(path) && !write
			bindingsRead := r.Method == http.MethodGet && path == "/api/control-plane/bindings"
			if write || (!replicationRead && !bindingsRead) {
				account := strings.TrimSpace(r.URL.Query().Get("user"))
				if write || account == "" || st.conflicts[account] {
					respondJSON(w, http.StatusConflict, map[string]any{
						"error":    "controller_conflict",
						"accounts": st.conflictIDs,
					})
					return
				}
			}
		}
		if st.frozen && isControlPlaneWrite(r) && !isTransferPath(path) {
			// ?user= 不能作为放行依据：PUT /api/users/u1?user=u_other 改的是 u1。
			// 交接期间所有控制面写（含 control-sync push）统一冻结。
			respondJSON(w, http.StatusLocked, map[string]any{
				"error":       "control_plane_quiesced",
				"transfer_id": st.transferID,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

type transferCallerMode uint8

const (
	// transferSyncOnly 只允许主控回环或 control-sync token。
	transferSyncOnly transferCallerMode = iota
	// transferTargetRelay 额外允许目标实例的 relay token（ready/abort），
	// 目标本身是 edge/worker，不能先被角色门槛挡掉。
	transferTargetRelay
	// transferTargetRead 允许目标用 relay token 或 legacy control-sync token
	// 读取自己那一次 transfer 的终态。
	transferTargetRead
	// transferTargetRelayList 允许目标用 relay token 按 instance 查 active transfer，
	// 供没有界面的 worker 轮询自己是否被指定为继任者。
	transferTargetRelayList
	// transferBrowserRead / transferBrowserWrite 让主控面板按仓库现有「控制面 API
	// 不鉴权」惯例调用交接端点，只额外要求同源浏览器请求。
	transferBrowserRead
	transferBrowserWrite
)

func hasTransferMode(modes []transferCallerMode, want transferCallerMode) bool {
	for _, mode := range modes {
		if mode == want {
			return true
		}
	}
	return false
}

// transferBrowserOriginAllowed 只挡跨站浏览器提交。Origin 缺失时按现有无鉴权
// 控制面 API 的惯例放行；这不是鉴权，用户已明确选择沿用仓库的 API 边界。
func transferBrowserOriginAllowed(r *http.Request) bool {
	if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site == "cross-site" {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return false
		}
		return strings.EqualFold(u.Host, r.Host)
	}
	// 同源 GET 通常不带 Origin，但带 Sec-Fetch-Site；没有两者就不是浏览器请求。
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "same-origin")
}

func (h *HTTPHandler) transferControllerOnly(w http.ResponseWriter, r *http.Request, modes ...transferCallerMode) bool {
	if h.ControlPlaneTransfers == nil {
		respondError(w, http.StatusNotFound, errInvalidRequest("controller transfers unavailable"))
		return false
	}
	controller := h.NodeRole.Capabilities().AuthoritativeControlPlane
	if isLoopbackRequest(r) {
		if !controller {
			respondError(w, http.StatusForbidden, errInvalidRequest("controller transfers are controller-only"))
			return false
		}
		return true
	}
	// 签名覆盖 POST 的原始 body：先完整读入再放回，handler 才能继续解码。
	body, err := readSyncBody(r)
	if err != nil {
		h.transferUnauthorized(w)
		return false
	}
	syncOK := h.ControlSyncToken != "" && controlsync.VerifySyncRequest(r, body, controlsync.SyncVerifyOptions{
		Token: h.ControlSyncToken, Nonces: h.syncNonceCache(),
	}) == nil
	if syncOK && controller {
		return true
	}
	if syncOK && hasTransferMode(modes, transferTargetRead) && h.transferTargetSyncAuthorized(r) {
		return true
	}
	if hasTransferMode(modes, transferTargetRead) && h.transferTargetRelayAuthorized(r) {
		return true
	}
	if hasTransferMode(modes, transferTargetRelay) && h.transferTargetRelayAuthorized(r) {
		return true
	}
	if hasTransferMode(modes, transferTargetRelayList) && h.transferRelayListAuthorized(r) {
		return true
	}
	if hasTransferMode(modes, transferBrowserRead) && controller && transferBrowserOriginAllowed(r) {
		return true
	}
	if hasTransferMode(modes, transferBrowserWrite) && controller && transferBrowserOriginAllowed(r) {
		return true
	}
	if !controller {
		respondError(w, http.StatusForbidden, errInvalidRequest("controller transfers are controller-only"))
		return false
	}
	h.transferUnauthorized(w)
	return false
}

// transferTargetSyncAuthorized 覆盖 edge 继任者没有 relay token 的情况：
// legacy control-sync token 是共享凭据，用 transfer 的 to_instance_id 与请求
// instance 头对齐，至少保证它读的是自己那次交接。
func (h *HTTPHandler) transferTargetSyncAuthorized(r *http.Request) bool {
	instanceID := strings.TrimSpace(relayRequestInstance(r))
	if instanceID == "" {
		return false
	}
	if role := strings.TrimSpace(r.URL.Query().Get("role")); role != "" && role != "edge" {
		return false
	}
	tr, err := h.ControlPlaneTransfers.Get(r.Context(), chi.URLParam(r, "id"))
	return err == nil && tr.ToInstanceID == instanceID
}

// transferRelayListAuthorized 让继任者用自身 relay 凭据查询「有没有指定我」。
// 列表不带 transfer id，所以实例身份和签名必须同时约束查询参数。
func (h *HTTPHandler) transferRelayListAuthorized(r *http.Request) bool {
	token := relayRequestToken(r)
	instanceID := strings.TrimSpace(r.URL.Query().Get("instance_id"))
	if token == "" || instanceID == "" || h.RelayTokens == nil {
		return false
	}
	rec, err := h.RelayTokens.VerifyRelayToken(r.Context(), instanceID, token, time.Now())
	if err != nil || rec.InstanceID != instanceID || rec.RevokedAt != nil {
		return false
	}
	if rec.Role != "worker" && rec.Role != "edge" {
		return false
	}
	if role := strings.TrimSpace(r.URL.Query().Get("role")); role != "" && role != rec.Role {
		return false
	}
	return verifyRelaySignature(r, token, h.syncNonceCache()) == nil
}

func (h *HTTPHandler) transferUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="control-sync"`)
	respondError(w, http.StatusUnauthorized, errControlSyncUnauthorized)
}

// transferTargetRelayAuthorized 只认与交接目标 instance 完全相同的 relay token。
// 口令 hash 虽然不在这条路径上，但 ready / abort 足以改变交接状态，不能靠裸 token 放行。
func (h *HTTPHandler) transferTargetRelayAuthorized(r *http.Request) bool {
	token := relayRequestToken(r)
	instanceID := relayRequestInstance(r)
	if token == "" || instanceID == "" || h.RelayTokens == nil {
		return false
	}
	tr, err := h.ControlPlaneTransfers.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil || tr.ToInstanceID == "" || tr.ToInstanceID != instanceID {
		return false
	}
	rec, err := h.RelayTokens.VerifyRelayToken(r.Context(), instanceID, token, time.Now())
	if err != nil || rec.InstanceID != instanceID || rec.RevokedAt != nil {
		return false
	}
	if rec.Role != "worker" && rec.Role != "edge" {
		return false
	}
	if role := strings.TrimSpace(r.URL.Query().Get("role")); role != "" && role != rec.Role {
		return false
	}
	return verifyRelaySignature(r, token, h.syncNonceCache()) == nil
}

func transferErrorStatus(err error) int {
	switch {
	case errors.Is(err, controlsync.ErrTransferNotFound):
		return http.StatusNotFound
	case errors.Is(err, controlsync.ErrTransferConflict),
		errors.Is(err, controlsync.ErrTransferCommitted),
		errors.Is(err, controlsync.ErrTransferState),
		errors.Is(err, controlsync.ErrControllerConflict):
		return http.StatusConflict
	case errors.Is(err, controlsync.ErrTransferInvalidInput),
		errors.Is(err, controlsync.ErrTransferTargetSelf),
		errors.Is(err, controlsync.ErrTransferTarget),
		errors.Is(err, controlsync.ErrTransferAccount):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}

func writeTransferError(w http.ResponseWriter, err error) {
	status := transferErrorStatus(err)
	if status == http.StatusInternalServerError {
		respondError(w, status, err)
		return
	}
	respondJSON(w, status, map[string]any{
		"error":   err.Error(),
		"code":    transferErrorCode(err),
		"message": err.Error(),
	})
}

func transferErrorCode(err error) string {
	switch {
	case errors.Is(err, controlsync.ErrTransferNotFound):
		return "transfer_not_found"
	case errors.Is(err, controlsync.ErrTransferConflict):
		return "transfer_conflict"
	case errors.Is(err, controlsync.ErrTransferCommitted):
		return "transfer_already_committed"
	case errors.Is(err, controlsync.ErrTransferState):
		return "transfer_invalid_state"
	case errors.Is(err, controlsync.ErrTransferTargetSelf):
		return "transfer_target_is_self"
	case errors.Is(err, controlsync.ErrTransferTarget):
		return "transfer_target_not_registered"
	case errors.Is(err, controlsync.ErrTransferAccount):
		return "transfer_account_not_bound"
	case errors.Is(err, controlsync.ErrControllerConflict):
		return "controller_conflict"
	default:
		return "transfer_invalid_input"
	}
}

func (h *HTTPHandler) handleControlPlaneTransferCreate(w http.ResponseWriter, r *http.Request) {
	if !h.transferControllerOnly(w, r, transferSyncOnly, transferBrowserWrite) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, controlsync.SyncMaxBodyBytes+1))
	if err != nil || len(body) > controlsync.SyncMaxBodyBytes {
		respondError(w, http.StatusBadRequest, errInvalidRequest("transfer body unreadable"))
		return
	}
	var req controlsync.TransferCreate
	if err := json.Unmarshal(body, &req); err != nil || !isObjectJSON(body) {
		respondError(w, http.StatusBadRequest, errInvalidRequest("transfer body must be a JSON object"))
		return
	}
	req.FromControllerID = h.ControllerID
	if req.FromControllerID == "" {
		req.FromControllerID = h.NodeID
	}
	req.FromInstanceID = h.InstanceID
	tr, err := h.ControlPlaneTransfers.Create(r.Context(), req)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	respondJSON(w, http.StatusCreated, tr)
}

func (h *HTTPHandler) handleControlPlaneTransferGet(w http.ResponseWriter, r *http.Request) {
	if !h.transferControllerOnly(w, r, transferTargetRead) {
		return
	}
	tr, err := h.ControlPlaneTransfers.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeTransferError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, tr)
}

func (h *HTTPHandler) handleControlPlaneTransferList(w http.ResponseWriter, r *http.Request) {
	if !h.transferControllerOnly(w, r, transferSyncOnly, transferTargetRelayList, transferBrowserRead) {
		return
	}
	trs, err := h.ControlPlaneTransfers.ListActive(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	if instanceID := strings.TrimSpace(r.URL.Query().Get("instance_id")); instanceID != "" {
		filtered := trs[:0]
		for _, tr := range trs {
			if tr.ToInstanceID == instanceID {
				filtered = append(filtered, tr)
			}
		}
		trs = filtered
	}
	respondJSON(w, http.StatusOK, map[string]any{"transfers": trs})
}

func (h *HTTPHandler) handleControlPlaneTransferReady(w http.ResponseWriter, r *http.Request) {
	if !h.transferControllerOnly(w, r, transferTargetRelay) {
		return
	}
	tr, err := h.ControlPlaneTransfers.Ready(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeTransferError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, tr)
}

func (h *HTTPHandler) handleControlPlaneTransferCommit(w http.ResponseWriter, r *http.Request) {
	if !h.transferControllerOnly(w, r, transferSyncOnly, transferBrowserWrite) {
		return
	}
	tr, err := h.ControlPlaneTransfers.Commit(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeTransferError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, tr)
}

func (h *HTTPHandler) handleControlPlaneTransferAbort(w http.ResponseWriter, r *http.Request) {
	if !h.transferControllerOnly(w, r, transferTargetRelay, transferBrowserWrite) {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	// 空 body 也允许（abort 理由可省）。
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	tr, err := h.ControlPlaneTransfers.Abort(r.Context(), chi.URLParam(r, "id"), body.Reason)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, tr)
}

type snapshotCallerKind uint8

const (
	snapshotCallerNone snapshotCallerKind = iota
	snapshotCallerLegacySync
	snapshotCallerTargetRelay
)

// snapshotCaller 接受两类凭据，且都不记录 token 本身：
//  1. legacy control-sync token（带完整签名）；
//  2. relay token，且它的 instance 正是某次 active transfer 的继任者。
//
// 普通 relay token 不能读快照 —— 否则任何 worker 都能拿到口令 hash。
func (h *HTTPHandler) snapshotCaller(r *http.Request) snapshotCallerKind {
	token := relayRequestToken(r)
	if token == "" {
		return snapshotCallerNone
	}
	if h.ControlSyncToken != "" && token == h.ControlSyncToken {
		role := strings.TrimSpace(r.URL.Query().Get("role"))
		if role != "" && role != "edge" {
			return snapshotCallerNone
		}
		if verifyRelaySignature(r, token, h.syncNonceCache()) != nil {
			return snapshotCallerNone
		}
		return snapshotCallerLegacySync
	}
	instanceID := relayRequestInstance(r)
	if h.RelayTokens == nil || instanceID == "" || h.ControlPlaneTransfers == nil {
		return snapshotCallerNone
	}
	if !h.ControlPlaneTransfers.IsActiveTarget(r.Context(), instanceID) {
		return snapshotCallerNone
	}
	rec, err := h.RelayTokens.VerifyRelayToken(r.Context(), instanceID, token, time.Now())
	if err != nil || rec.InstanceID != instanceID {
		return snapshotCallerNone
	}
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	if role != "" && role != rec.Role {
		return snapshotCallerNone
	}
	if verifyRelaySignature(r, token, h.syncNonceCache()) != nil {
		return snapshotCallerNone
	}
	return snapshotCallerTargetRelay
}

// snapshotTransferAuthorized 把快照读绑定到具体交接，而不是只靠共享 token / 角色。
// legacy edge 也持有 control-sync token，没有 transfer 校验就能拿到全账户快照。
func (h *HTTPHandler) snapshotTransferAuthorized(r *http.Request, role string) bool {
	if h.ControlPlaneTransfers == nil {
		return false
	}
	transferID := strings.TrimSpace(r.URL.Query().Get("transfer_id"))
	if transferID == "" {
		return false
	}
	instanceID := relayRequestInstance(r)
	if instanceID == "" {
		return false
	}
	tr, err := h.ControlPlaneTransfers.Get(r.Context(), transferID)
	if err != nil || tr.ID != transferID || tr.ToInstanceID != instanceID || tr.TargetRole != role {
		return false
	}
	// ready 之前（quiesce/snapshot/standby）需要快照；commit 之后继任者重启恢复时
	// 还要拿同一份快照补齐本地导入。abort 与终态之后不再开放。
	switch tr.State {
	case controlsync.TransferQuiesce, controlsync.TransferSnapshot,
		controlsync.TransferStandby, controlsync.TransferCommit:
		return true
	default:
		return false
	}
}

func (h *HTTPHandler) handleControlSyncSnapshot(w http.ResponseWriter, r *http.Request) {
	caller := h.snapshotCaller(r)
	if caller == snapshotCallerNone {
		respondError(w, http.StatusForbidden, errControlSyncUnauthorized)
		return
	}
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	if role == "" {
		role = "edge"
	}
	if !h.snapshotTransferAuthorized(r, role) {
		respondError(w, http.StatusForbidden, errControlSyncUnauthorized)
		return
	}
	if h.ControlPlaneTransfers == nil {
		respondError(w, http.StatusNotFound, errInvalidRequest("transfer service unavailable"))
		return
	}
	baseRev := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("base_rev")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			respondError(w, http.StatusBadRequest, errInvalidRequest("base_rev must be a non-negative integer"))
			return
		}
		baseRev = parsed
	}
	snapshot, err := h.ControlPlaneTransfers.Snapshot(r.Context(), h.ControlSyncRegistry, baseRev)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	resp := map[string]any{
		"schema_version": snapshot.SchemaVersion,
		"generation":     snapshot.Generation,
		"base_rev":       snapshot.BaseRev,
		"head_rev":       snapshot.HeadRev,
		"domains":        snapshot.Domains,
		"users":          snapshot.Users,
		"bindings":       snapshot.Bindings,
		"snapshot_hash":  snapshot.SnapshotHash,
	}
	// 只有继任者的 relay token 才拿到 control-sync token；legacy edge 本来就有它。
	if caller == snapshotCallerTargetRelay && h.ControlSyncToken != "" {
		resp["control_sync_token"] = h.ControlSyncToken
	}
	respondJSON(w, http.StatusOK, resp)
}
