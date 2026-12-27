package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

type projectReceiptEntry struct {
	handler *HTTPHandler
	command string
	expires time.Time
}

var projectReceipts = struct {
	sync.Mutex
	entries map[string]projectReceiptEntry
}{entries: make(map[string]projectReceiptEntry)}

func projectPeerIssue(h *HTTPHandler, cmd projectPeerCommand) (string, error) {
	cmd.Receipt = ""
	data, err := json.Marshal(cmd)
	if err != nil {
		return "", err
	}
	var raw [32]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", err
	}
	key := hex.EncodeToString(raw[:])
	now := time.Now()
	projectReceipts.Lock()
	defer projectReceipts.Unlock()
	for k, v := range projectReceipts.entries {
		if !v.expires.After(now) {
			delete(projectReceipts.entries, k)
		}
	}
	projectReceipts.entries[key] = projectReceiptEntry{h, string(data), now.Add(time.Minute)}
	return key, nil
}

func (h *HTTPHandler) handleProjectPeerReceipt(w http.ResponseWriter, r *http.Request) {
	if !h.NodeRole.IsController() || !h.lifecycleNodeTokenOK(r) {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid project receipt"))
		return
	}
	var cmd projectPeerCommand
	if !decodeProjectCommand(w, r, &cmd) {
		return
	}
	receipt := cmd.Receipt
	cmd.Receipt = ""
	data, err := json.Marshal(cmd)
	if err != nil || receipt == "" || h.AppContext == nil || cmd.Account != h.AppContext.RuntimeUserID() || len(r.URL.Query()["user"]) != 1 || r.URL.Query().Get("user") != cmd.Account {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid project receipt"))
		return
	}
	projectReceipts.Lock()
	entry, found := projectReceipts.entries[receipt]
	if found {
		delete(projectReceipts.entries, receipt)
	}
	projectReceipts.Unlock()
	if !found || entry.handler != h || entry.command != string(data) || !entry.expires.After(time.Now()) {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid project receipt"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
