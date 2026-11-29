package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"mindfs/server/internal/controlsync"
)

// RelayTokenVerifier 由控制面 store 实现：按 instance 查独立 relay 凭据。
// 放成接口是为了让 HTTP 层不依赖 sqlite 具体存储，也让测试能注入假实现。
type RelayTokenVerifier interface {
	VerifyRelayToken(ctx context.Context, instanceID, token string, now time.Time) (controlsync.RelayToken, error)
}

// verifyRelayRequest 先按 X-MindFS-Instance 找 relay token；有记录就只认它，
// 没有才回落到 legacy ControlSyncToken。两种情况下签名涵义不变（时间戳 + nonce +
// 规范化查询串），role 作为查询参数被一起签进去。
//
// 这里刻意不把 instance 头纳入签名（见 controlsync.SignSyncRequest）：它只是索引，
// 真正授权的是 token 本身与它绑定的角色。
func (h *HTTPHandler) verifyRelayRequest(r *http.Request) error {
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	if role == "" {
		// 旧 edge 客户端不带 role；legacy 凭据只对应 edge。
		role = "edge"
	}
	if role != "worker" && role != "edge" {
		return controlsync.ErrSyncUnauthorized
	}
	instanceID := relayRequestInstance(r)
	token := relayRequestToken(r)
	if instanceID != "" && token != "" && token != h.ControlSyncToken && h.RelayTokens != nil {
		rec, err := h.RelayTokens.VerifyRelayToken(r.Context(), instanceID, token, time.Now())
		if err == nil {
			if rec.Role != role {
				return controlsync.ErrSyncUnauthorized
			}
			return verifyRelaySignature(r, token, h.syncNonceCache())
		}
		if !errors.Is(err, controlsync.ErrRelayTokenNotFound) {
			return controlsync.ErrSyncUnauthorized
		}
	}
	// legacy 凭据属于 edge，不能拿它冒充 worker。
	if role != "edge" {
		return controlsync.ErrSyncUnauthorized
	}
	return verifyRelaySignature(r, h.ControlSyncToken, h.syncNonceCache())
}

func relayRequestInstance(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get(controlsync.SyncInstanceHeader)); id != "" {
		return id
	}
	return strings.TrimSpace(r.URL.Query().Get("instance_id"))
}

func relayRequestToken(r *http.Request) string {
	const prefix = "Bearer "
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) <= len(prefix) || !strings.HasPrefix(auth, prefix) {
		return ""
	}
	return strings.TrimSpace(auth[len(prefix):])
}

// relayRequestRole 返回已签名的角色参数；给节点表/edge 记录落库用。
// 调用前必须先通过 verifyRelayRequest。
func relayRequestRole(r *http.Request) string {
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	if role == "" {
		return "edge"
	}
	return role
}
