package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// handleCompletionRead 接收一条「完成提示已读」回执。提示的删除走现有轮询：
// 其他设备下一次 /api/replying-sessions 就会拿到 completedRead 事件并撤掉提示。
func (h *HTTPHandler) handleCompletionRead(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil || h.AppContext.GetSessionStreamHub() == nil {
		respondJSON(w, http.StatusOK, map[string]any{"read": 0})
		return
	}
	var req struct {
		RootID       string `json:"root_id"`
		RootIDCamel  string `json:"rootId"`
		SessionKey   string `json:"session_key"`
		SessionCamel string `json:"sessionKey"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && err != io.EOF {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid completion read payload"))
		return
	}
	rootID := firstNonEmpty(req.RootID, req.RootIDCamel, r.URL.Query().Get("root"))
	sessionKey := firstNonEmpty(req.SessionKey, req.SessionCamel, r.URL.Query().Get("session_key"))
	if strings.TrimSpace(sessionKey) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("session_key required"))
		return
	}
	count := h.AppContext.GetSessionStreamHub().MarkCompletionRead(rootID, sessionKey)
	respondJSON(w, http.StatusOK, map[string]any{"read": count})
}
