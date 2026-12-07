package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

// WorkflowRelayClient 是 worker 侧调用主控发布/删除的端口。
// 生产实现是 controlsync.WorkflowRelayClient；测试注入假实现。
type WorkflowRelayClient interface {
	Publish(ctx context.Context, req controlsync.WorkflowPublishRequest) (kanban.WorkflowVersion, error)
	Delete(ctx context.Context, req controlsync.WorkflowDeleteRequest) error
}

const workflowRelayBodyLimit = 4 << 20

// requireWorkflowRelayWorker 复用 relay 隧道鉴权：token + 时间戳 + nonce + 签名，
// 并额外要求签名里的 role=worker。任何一个不满足都回 401，不泄露细节。
func (h *HTTPHandler) requireWorkflowRelayWorker(w http.ResponseWriter, r *http.Request) bool {
	// 发布库只在主控有一份真相；edge 的副本若接受写入会经同步回流，
	// 绕过发布审计，因此这两类角色一律 403。
	if !nodeinfo.Normalize(string(h.NodeRole)).IsController() {
		respondError(w, http.StatusForbidden, errInvalidRequest("workflow relay endpoints are control-plane only"))
		return false
	}
	if err := h.verifyRelayRequest(r); err != nil {
		respondError(w, http.StatusUnauthorized, errInvalidRequest("unauthorized"))
		return false
	}
	if relayRequestRole(r) != "worker" {
		respondError(w, http.StatusUnauthorized, errInvalidRequest("relay role must be worker"))
		return false
	}
	return true
}

// readVerifiedRelayBody 先比对 body_sha256（签名覆盖查询串，body 不进签名），
// 再返回原始字节供解码。
func readVerifiedRelayBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	want := strings.TrimSpace(r.URL.Query().Get("body_sha256"))
	body, err := io.ReadAll(io.LimitReader(r.Body, workflowRelayBodyLimit))
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("read body failed"))
		return nil, false
	}
	if want == "" {
		respondError(w, http.StatusUnauthorized, errInvalidRequest("body_sha256 required"))
		return nil, false
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != strings.ToLower(want) {
		respondError(w, http.StatusUnauthorized, errInvalidRequest("body hash mismatch"))
		return nil, false
	}
	return body, true
}

func (h *HTTPHandler) relayNodeIdentity(r *http.Request) string {
	instance := strings.TrimSpace(relayRequestInstance(r))
	if instance == "" {
		return ""
	}
	return "node:" + instance
}

func (h *HTTPHandler) handleControlSyncWorkflowCatalog(w http.ResponseWriter, r *http.Request) {
	if !h.requireWorkflowRelayWorker(w, r) {
		return
	}
	store, ok := h.workflowStore(w)
	if !ok {
		return
	}
	state, err := store.ExportForSync()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	deleted, err := store.ListDeleted(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"metas":    state.Metas,
		"drafts":   state.Drafts,
		"versions": state.Versions,
		"deleted":  deleted,
	})
}

func (h *HTTPHandler) handleControlSyncWorkflowPublish(w http.ResponseWriter, r *http.Request) {
	if !h.requireWorkflowRelayWorker(w, r) {
		return
	}
	by := h.relayNodeIdentity(r)
	if by == "" {
		respondError(w, http.StatusUnauthorized, errInvalidRequest("relay instance required"))
		return
	}
	body, ok := readVerifiedRelayBody(w, r)
	if !ok {
		return
	}
	var req controlsync.WorkflowPublishRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	store, ok := h.workflowStore(w)
	if !ok {
		return
	}
	v, err := store.AppendPublishedVersion(r.Context(), kanban.WorkflowVersionAppend{
		WorkflowID:  req.WorkflowID,
		Name:        req.Name,
		Description: req.Description,
		RootID:      req.RootID,
		Graph:       req.Graph,
		Parameters:  req.Parameters,
		RequestID:   req.RequestID,
	}, by)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"version": v})
}

func (h *HTTPHandler) handleControlSyncWorkflowDelete(w http.ResponseWriter, r *http.Request) {
	if !h.requireWorkflowRelayWorker(w, r) {
		return
	}
	by := h.relayNodeIdentity(r)
	if by == "" {
		respondError(w, http.StatusUnauthorized, errInvalidRequest("relay instance required"))
		return
	}
	body, ok := readVerifiedRelayBody(w, r)
	if !ok {
		return
	}
	var req controlsync.WorkflowDeleteRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	store, ok := h.workflowStore(w)
	if !ok {
		return
	}
	err := store.DeletePublishedWorkflow(r.Context(), req.WorkflowID, req.LatestVersion, req.Confirm, by)
	switch {
	case err == nil:
		respondJSON(w, http.StatusOK, map[string]any{"deleted": strings.TrimSpace(req.WorkflowID)})
	case errors.Is(err, kanban.ErrDeleteConfirmMismatch):
		respondError(w, http.StatusBadRequest, err)
	case errors.Is(err, kanban.ErrDeleteForbidden):
		respondError(w, http.StatusForbidden, err)
	case errors.Is(err, kanban.ErrVersionNotFound), errors.Is(err, kanban.ErrDraftNotFound):
		respondError(w, http.StatusNotFound, err)
	default:
		respondError(w, http.StatusInternalServerError, err)
	}
}
