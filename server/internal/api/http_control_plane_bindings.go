package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

func (h *HTTPHandler) handleControlPlaneBindingsClaim(w http.ResponseWriter, r *http.Request) {
	if !h.bindingControllerOnly(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, controlsync.SyncMaxBodyBytes+1))
	if err != nil || len(body) > controlsync.SyncMaxBodyBytes {
		respondError(w, http.StatusBadRequest, errInvalidRequest("claim body unreadable"))
		return
	}
	var req controlsync.ClaimRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("claim body invalid JSON"))
		return
	}
	if !isObjectJSON(body) {
		respondError(w, http.StatusBadRequest, errInvalidRequest("claim body must be an object"))
		return
	}
	if err := req.Validate(); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	binding, err := h.ControlPlaneBindings.ClaimBinding(r.Context(), req)
	if err != nil {
		var conflict controlsync.BindingConflictError
		if errors.As(err, &conflict) {
			respondJSON(w, http.StatusConflict, map[string]any{
				"error":   "controller_conflict",
				"binding": conflict.Binding,
			})
			return
		}
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, binding)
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

// applyPairingClaims 在 /head 探测里处理可选 claim。
// 冲突发生在落 token / 改配置 / 启动同步之前：配对端拿到 409 就停下。
func (h *HTTPHandler) applyPairingClaims(r *http.Request) (int, any, bool) {
	hints, err := parseClaimHeaders(r.Header)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": err.Error()}, true
	}
	if len(hints.Accounts) == 0 {
		return 0, nil, false // 旧 edge 的路径：完全不碰绑定表
	}
	if !h.NodeRole.Capabilities().AuthoritativeControlPlane || h.ControlPlaneBindings == nil {
		return http.StatusForbidden, map[string]any{"error": "controller bindings are controller-only"}, true
	}
	for _, account := range hints.Accounts {
		_, err := h.ControlPlaneBindings.ClaimBinding(r.Context(), controlsync.ClaimRequest{
			AccountID:            account,
			ControllerID:         hints.ControllerID,
			ControllerInstanceID: hints.ControllerInstanceID,
			Generation:           hints.Generation,
			Takeover:             hints.Takeover,
		})
		if err == nil {
			continue
		}
		var conflict controlsync.BindingConflictError
		if errors.As(err, &conflict) {
			return http.StatusConflict, map[string]any{
				"error":   "controller_conflict",
				"binding": conflict.Binding,
			}, true
		}
		return http.StatusBadRequest, map[string]any{"error": err.Error()}, true
	}
	return 0, nil, false
}

func isObjectJSON(body []byte) bool {
	var probe map[string]json.RawMessage
	return json.Unmarshal(body, &probe) == nil && probe != nil
}
