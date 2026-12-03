package api

import (
	"net/http"

	"mindfs/internal/codexsync"
)

func agentConfigSyncResult(status codexsync.Result) codexsync.Result {
	status.Harnesses = codexsync.HarnessStatuses()
	return status
}

func (h *HTTPHandler) handleAgentConfigSyncStatus(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, agentConfigSyncResult(codexsync.CurrentStatus()))
}

func (h *HTTPHandler) handleAgentConfigSyncRequest(w http.ResponseWriter, r *http.Request) {
	result := agentConfigSyncResult(codexsync.Request(r.Context()))
	// 同步被配置关闭时不能再排一次任务：前端据此隐藏入口，脚本也能拿到明确状态码。
	if result.State == "disabled" {
		respondError(w, http.StatusConflict, errInvalidRequest(result.Message))
		return
	}
	respondJSON(w, http.StatusAccepted, result)
}
