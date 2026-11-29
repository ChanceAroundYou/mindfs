package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"mindfs/server/internal/controlsync"
)

// ControlPlaneBindingService 是绑定端点和配对握手共用的能力面。
// 只有 controller 会拿到真实实现；worker/edge 即使直连本机也过不了角色守卫。
type ControlPlaneBindingService interface {
	ListBindings(ctx context.Context) ([]controlsync.Binding, error)
	ClaimBinding(ctx context.Context, req controlsync.ClaimRequest) (controlsync.Binding, error)
}

// bindingControllerOnly 是绑定写操作的显式角色门槛。
// 路由层已有 worker 的控制面守卫，这里再挡一层 edge：edge 上的控制面是副本，
// 不能在本机替权威 controller 做归属裁决。
func (h *HTTPHandler) bindingControllerOnly(w http.ResponseWriter, r *http.Request) bool {
	if !h.NodeRole.Capabilities().AuthoritativeControlPlane {
		respondError(w, http.StatusForbidden, errInvalidRequest("controller bindings are controller-only"))
		return false
	}
	if h.ControlPlaneBindings == nil {
		respondError(w, http.StatusNotFound, errInvalidRequest("controller bindings unavailable"))
		return false
	}
	return true
}

func (h *HTTPHandler) handleControlPlaneBindingsList(w http.ResponseWriter, r *http.Request) {
	if !h.bindingControllerOnly(w, r) {
		return
	}
	bindings, err := h.ControlPlaneBindings.ListBindings(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"bindings": bindings})
}

// handleControlPlaneBindingsClaim 有意关闭：HTTP 调用方无法证明自己是本机 controller，
// 而经 edge 代理到达的请求会带着主控的共享 token 绕过鉴权。启动 claim 走 store，
// 运行期换主只走 /api/control-plane/transfer/{id}/commit（P4-A 状态机）。
func (h *HTTPHandler) handleControlPlaneBindingsClaim(w http.ResponseWriter, _ *http.Request) {
	respondError(w, http.StatusForbidden, errInvalidRequest("claim requires local controller startup or transfer commit"))
}

// claimHeaders 是配对探测请求可选携带的绑定声明。没有账户头时全链路保持旧行为；
// 一组头里只要缺了身份，宁可 400，也不能悄悄把 claim 当成「没人要」跳过。
type claimHeaders struct {
	ControllerID         string
	ControllerInstanceID string
	Generation           int64
	Accounts             []string
	Takeover             bool
}

func parseClaimHeaders(header http.Header) (claimHeaders, error) {
	var hints claimHeaders
	hints.ControllerID = strings.TrimSpace(header.Get("X-MindFS-Controller-ID"))
	hints.ControllerInstanceID = strings.TrimSpace(header.Get("X-MindFS-Controller-Instance"))
	rawAccounts := strings.TrimSpace(header.Get("X-MindFS-Accounts"))
	if rawAccounts == "" {
		return hints, nil
	}
	for _, raw := range strings.Split(rawAccounts, ",") {
		if id := strings.TrimSpace(raw); id != "" {
			hints.Accounts = append(hints.Accounts, id)
		}
	}
	if len(hints.Accounts) == 0 || hints.ControllerID == "" || hints.ControllerInstanceID == "" {
		return hints, errors.New("claim headers: account list, controller id and instance are all required")
	}
	if raw := strings.TrimSpace(header.Get("X-MindFS-Controller-Generation")); raw != "" {
		gen, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || gen < 0 {
			return hints, errors.New("claim headers: invalid controller generation")
		}
		hints.Generation = gen
	}
	switch strings.TrimSpace(header.Get("X-MindFS-Takeover")) {
	case "", "0", "false":
	case "1", "true":
		hints.Takeover = true
	default:
		return hints, errors.New("claim headers: invalid takeover flag")
	}
	return hints, nil
}

// applyPairingClaims 拒绝 /head 上的 claim 头：这些头不在 HMAC 覆盖范围内，
// 任何持有 control-sync token 的 edge 都能替任意 controller 声明归属。
// 没有账户头时保持旧行为（纯探活），带账户头则显式拒绝，绝不静默忽略。
func (h *HTTPHandler) applyPairingClaims(r *http.Request) (int, any, bool) {
	if _, err := parseClaimHeaders(r.Header); err != nil {
		return http.StatusBadRequest, map[string]any{"error": err.Error()}, true
	}
	if strings.TrimSpace(r.Header.Get("X-MindFS-Accounts")) != "" {
		return http.StatusConflict, map[string]any{
			"error":   "claim_headers_disabled",
			"message": "use POST /api/control-plane/transfer instead",
		}, true
	}
	return 0, nil, false
}

func isObjectJSON(body []byte) bool {
	var probe map[string]json.RawMessage
	return json.Unmarshal(body, &probe) == nil && probe != nil
}
