package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/internal/codexsync"
)

// agentFilesAuthorize accepts only individually enrolled relay credentials, never
// the legacy control-sync token. The signature covers all query parameters.
func (h *HTTPHandler) agentFilesAuthorize(w http.ResponseWriter, r *http.Request) bool {
	if !h.NodeRole.Capabilities().AuthoritativeControlPlane {
		http.Error(w, "controller only", http.StatusForbidden)
		return false
	}
	if codexsync.CurrentStatus().State == "disabled" {
		http.Error(w, "managed files disabled", http.StatusServiceUnavailable)
		return false
	}
	if !h.transferRelayListAuthorized(r) {
		h.transferUnauthorized(w)
		return false
	}
	return true
}
func (h *HTTPHandler) handleAgentFilesManifest(w http.ResponseWriter, r *http.Request) {
	if !h.agentFilesAuthorize(w, r) {
		return
	}
	p, err := codexsync.ResolvePaths()
	if err != nil {
		http.Error(w, "paths unavailable", 500)
		return
	}
	if !codexsync.ManagedReady(p) {
		http.Error(w, "managed files not initialized", http.StatusConflict)
		return
	}
	files, err := codexsync.ManagedFiles(p)
	if err != nil {
		http.Error(w, "manifest unavailable", 500)
		return
	}
	if len(files) == 0 || files["AGENTS.md"] == "" {
		http.Error(w, "managed source is incomplete", http.StatusConflict)
		return
	}
	modes := make(map[string]bool, len(files))
	for name := range files {
		mode, modeErr := codexsync.ManagedMode(p, name)
		if modeErr != nil {
			http.Error(w, "manifest unavailable", 500)
			return
		}
		modes[name] = mode
	}
	respondJSON(w, 200, map[string]any{"files": files, "modes": modes})
}
func (h *HTTPHandler) handleAgentFilesContent(w http.ResponseWriter, r *http.Request) {
	if !h.agentFilesAuthorize(w, r) {
		return
	}
	p, err := codexsync.ResolvePaths()
	if err != nil || !codexsync.ManagedReady(p) {
		http.Error(w, "managed files not initialized", 409)
		return
	}
	name := r.URL.Query().Get("name")
	expected := r.URL.Query().Get("digest")
	if expected == "" {
		http.Error(w, "missing digest", 400)
		return
	}
	data, err := codexsync.ManagedRead(p, name)
	if err != nil {
		http.Error(w, "file unavailable", 404)
		return
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != expected {
		http.Error(w, "manifest changed", 409)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}
func (h *HTTPHandler) handleAgentFilesReceipt(w http.ResponseWriter, r *http.Request) {
	if !h.agentFilesAuthorize(w, r) {
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	if state != "synced" && state != "conflict" && state != "error" {
		http.Error(w, "invalid state", 400)
		return
	}
	p, err := codexsync.ResolvePaths()
	if err != nil {
		http.Error(w, "paths unavailable", 500)
		return
	}
	id := strings.TrimSpace(q.Get("instance_id"))
	sum := sha256.Sum256([]byte(id))
	dir := filepath.Join(p.StateDir, "managed-receipts")
	if err = os.MkdirAll(dir, 0700); err != nil {
		http.Error(w, "receipt unavailable", 500)
		return
	}
	body, _ := json.Marshal(map[string]string{"instance_id": id, "state": state, "at": time.Now().UTC().Format(time.RFC3339)})
	f, err := os.CreateTemp(dir, ".receipt-")
	if err != nil {
		http.Error(w, "receipt unavailable", 500)
		return
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(body)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, filepath.Join(dir, hex.EncodeToString(sum[:])+".json"))
	}
	if err != nil {
		http.Error(w, "receipt unavailable", 500)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
