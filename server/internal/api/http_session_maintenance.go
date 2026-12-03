package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"mindfs/server/internal/sessionmaintenance"
)

// handleSessionMaintenanceDiagnose 只读诊断；?session= 时只查该会话，否则批量。
func (h *HTTPHandler) handleSessionMaintenanceDiagnose(w http.ResponseWriter, r *http.Request) {
	rootID := chi.URLParam(r, "rootID")
	if rootID == "" {
		rootID = r.URL.Query().Get("root")
	}
	sessionKey := r.URL.Query().Get("session")
	var (
		report sessionmaintenance.Report
		err    error
	)
	if sessionKey != "" {
		report, err = h.service().SessionMaintenanceDiagnoseSession(r.Context(), rootID, sessionKey)
	} else {
		report, err = h.service().SessionMaintenanceDiagnose(r.Context(), rootID)
	}
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, report)
}

func maintenanceRootFromRequest(r *http.Request) string {
	if rootID := chi.URLParam(r, "rootID"); rootID != "" {
		return rootID
	}
	if rootID := r.URL.Query().Get("root"); rootID != "" {
		return rootID
	}
	return ""
}

// handleSessionMaintenanceCleanImages 只替换原生转录里的图片块，不动对话正文。
func (h *HTTPHandler) handleSessionMaintenanceCleanImages(w http.ResponseWriter, r *http.Request) {
	out, err := h.service().SessionMaintenanceCleanImages(r.Context(), maintenanceRootFromRequest(r), chi.URLParam(r, "key"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// handleSessionMaintenanceCleanLocks 只删 PID 已死的会话锁。
func (h *HTTPHandler) handleSessionMaintenanceCleanLocks(w http.ResponseWriter, r *http.Request) {
	out, err := h.service().SessionMaintenanceCleanLocks(r.Context())
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// handleSessionMaintenanceRescuePreview 只读预览救援：哪些图片/附件正文会被换掉。
func (h *HTTPHandler) handleSessionMaintenanceRescuePreview(w http.ResponseWriter, r *http.Request) {
	out, err := h.service().SessionMaintenanceRescuePreview(r.Context(), maintenanceRootFromRequest(r), chi.URLParam(r, "key"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

type maintenanceConfirmRequest struct {
	RootID  string `json:"root_id"`
	Confirm bool   `json:"confirm"`
}

func decodeMaintenanceConfirm(w http.ResponseWriter, r *http.Request) (maintenanceConfirmRequest, bool) {
	var req maintenanceConfirmRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return req, false
	}
	if req.RootID == "" {
		req.RootID = maintenanceRootFromRequest(r)
	}
	return req, true
}

// handleSessionMaintenanceRescue 必须 confirm:true 才写；写入前留 .bak。
func (h *HTTPHandler) handleSessionMaintenanceRescue(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeMaintenanceConfirm(w, r)
	if !ok {
		return
	}
	out, err := h.service().SessionMaintenanceRescue(r.Context(), req.RootID, chi.URLParam(r, "key"), req.Confirm)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// handleSessionMaintenanceRestore 从最近一份 .bak 还原，同样要求 confirm:true。
func (h *HTTPHandler) handleSessionMaintenanceRestore(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeMaintenanceConfirm(w, r)
	if !ok {
		return
	}
	out, err := h.service().SessionMaintenanceRestore(r.Context(), req.RootID, chi.URLParam(r, "key"), req.Confirm)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// handleSessionMaintenancePurgeEmpty 删空会话必须显式确认。
func (h *HTTPHandler) handleSessionMaintenancePurgeEmpty(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RootID  string `json:"root_id"`
		Confirm bool   `json:"confirm"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	rootID := req.RootID
	if rootID == "" {
		rootID = maintenanceRootFromRequest(r)
	}
	out, err := h.service().SessionMaintenancePurgeEmpty(r.Context(), rootID, chi.URLParam(r, "key"), req.Confirm)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}
