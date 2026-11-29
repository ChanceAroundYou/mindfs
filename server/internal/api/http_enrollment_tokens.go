package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/controlsync"
)

// EnrollmentTokenService 是控制面独占的 relay 凭据管理能力。
// worker/edge 永远不会拿到这个实现，路由虽然注册但 handler 直接 403。
type EnrollmentTokenService interface {
	IssueRelayToken(ctx context.Context, instanceID, role, name string, ttl time.Duration) (controlsync.RelayTokenIssued, error)
	ListRelayTokens(ctx context.Context) ([]controlsync.RelayToken, error)
	RevokeRelayToken(ctx context.Context, instanceID string) (bool, error)
}

type enrollmentTokenRequest struct {
	InstanceID string `json:"instance_id"`
	Role       string `json:"role"`
	Name       string `json:"name"`
	TTLHours   int    `json:"ttl_hours"`
}

type enrollmentTokenResponse struct {
	controlsync.RelayTokenIssued
	ExpiresAt time.Time `json:"expires_at"`
}

func (h *HTTPHandler) handleEnrollmentTokenCreate(w http.ResponseWriter, r *http.Request) {
	if !h.enrollmentAllowed(w, r) {
		return
	}
	var req enrollmentTokenRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid enrollment token request"))
		return
	}
	ttl, err := enrollmentTTL(req.TTLHours)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	issued, err := h.EnrollmentTokens.IssueRelayToken(r.Context(), req.InstanceID, req.Role, req.Name, ttl)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusCreated, enrollmentTokenResponse{
		RelayTokenIssued: issued,
		ExpiresAt:        time.Now().Add(ttl).UTC(),
	})
}

// enrollmentTTL 默认 24 小时，上限 30 天：relay token 只签发一次明文，
// 长期有效的凭据与「独立、可吊销」的目的相悖。
func enrollmentTTL(hours int) (time.Duration, error) {
	if hours == 0 {
		hours = 24
	}
	if hours < 0 || hours > 24*30 {
		return 0, errInvalidRequest("ttl_hours must be between 1 and 720")
	}
	return time.Duration(hours) * time.Hour, nil
}

func (h *HTTPHandler) handleEnrollmentTokenList(w http.ResponseWriter, r *http.Request) {
	if !h.enrollmentAllowed(w, r) {
		return
	}
	tokens, err := h.EnrollmentTokens.ListRelayTokens(r.Context())
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("enrollment token store unavailable"))
		return
	}
	respondJSONList(w, r, tokens)
}

func (h *HTTPHandler) handleEnrollmentTokenRevoke(w http.ResponseWriter, r *http.Request) {
	if !h.enrollmentAllowed(w, r) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "instance_id"))
	if id == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("instance_id required"))
		return
	}
	ok, err := h.EnrollmentTokens.RevokeRelayToken(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("enrollment token store unavailable"))
		return
	}
	if !ok {
		respondError(w, http.StatusNotFound, errInvalidRequest("relay token not found"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// enrollmentAllowed 把控制面管理端点限制在 controller：worker 没有控制面库，
// edge 只有副本，都不该签发全站可用的 relay 凭据。签名与同步通道同源，
// 只是 GET/DELETE 没有 body，签规范化查询串。
func (h *HTTPHandler) enrollmentAllowed(w http.ResponseWriter, r *http.Request) bool {
	if !h.NodeRole.Capabilities().AcceptsEnrollment || h.EnrollmentTokens == nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("enrollment tokens are controller-only"))
		return false
	}
	if h.ControlSyncToken == "" || h.verifyEnrollmentSignature(r) != nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="control-sync"`)
		respondError(w, http.StatusUnauthorized, errControlSyncUnauthorized)
		return false
	}
	return true
}

func (h *HTTPHandler) verifyEnrollmentSignature(r *http.Request) error {
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, controlsync.SyncMaxBodyBytes+1))
		if err != nil || len(body) > controlsync.SyncMaxBodyBytes {
			return errors.New("enrollment: body unreadable")
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
	}
	if len(body) == 0 {
		q := r.URL.Query()
		q.Del("_")
		body = []byte(q.Encode())
	}
	return controlsync.VerifySyncRequest(r, body, controlsync.SyncVerifyOptions{
		Token:  h.ControlSyncToken,
		Nonces: h.syncNonceCache(),
	})
}
