package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
)

type projectReceiptEntry struct {
	handler   *HTTPHandler
	command   string
	expires   time.Time
	authority actionclass.Request
	turnCheck func(context.Context) error
}

var projectReceipts = struct {
	sync.Mutex
	entries map[string]projectReceiptEntry
}{entries: make(map[string]projectReceiptEntry)}

func projectPeerIssue(h *HTTPHandler, cmd projectPeerCommand, authority actionclass.Request, turnCheck func(context.Context) error) (string, error) {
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
	projectReceipts.entries[key] = projectReceiptEntry{h, string(data), now.Add(time.Minute), authority, turnCheck}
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
	entry, ok := h.consumeProjectPeerReceipt(cmd)
	if !ok || h.AppContext == nil || cmd.Account != h.AppContext.RuntimeUserID() || len(r.URL.Query()["user"]) != 1 || r.URL.Query().Get("user") != cmd.Account {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid project receipt"))
		return
	}
	if h.LocalAgentAuthority == nil || h.TargetExecutionRecheck == nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("project authority unavailable"))
		return
	}
	if h.AppContext.Auth != nil {
		user, err := h.AppContext.Auth.Get(cmd.Account)
		if err != nil || user.Disabled || (entry.authority.Actor.Role == actionclass.RoleOperator && !user.Primary) {
			respondError(w, http.StatusForbidden, errInvalidRequest("account no longer active"))
			return
		}
	} else if entry.authority.Actor.Role == actionclass.RoleOperator || entry.authority.Actor.Role == actionclass.RoleRouter {
		respondError(w, http.StatusForbidden, errInvalidRequest("account identity unavailable"))
		return
	}
	if cmd.DocumentPath != "" && (!cmd.validAction() || entry.authority.Actor.Role != actionclass.RoleRouter || entry.turnCheck == nil) {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid document authorization"))
		return
	}
	if cmd.Action == agentgw.ActionProjectRouterEditDocument && (entry.authority.Actor.Role != actionclass.RoleRouter || entry.turnCheck == nil) {
		respondError(w, http.StatusForbidden, errInvalidRequest("invalid document authorization"))
		return
	}
	if m := cmd.Message; m != nil {
		a := entry.authority
		if !cmd.validAction() || h.ChatProjectMessage == nil || a.Actor.UserID != cmd.Account || a.Actor.SessionKey != m.Session ||
			a.Target.NodeID != cmd.Target || a.Target.RootID != cmd.Root || a.Target.TaskID != m.Task {
			respondError(w, 403, errInvalidRequest("invalid task message receipt"))
			return
		}
		if ref, ok := h.ChatProjectMessage(r.Context(), a); !ok || ref != cmd.Ref {
			respondError(w, 403, errInvalidRequest("task message revoked"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if cmd.Read != nil {
		if cmd.Write != nil || actionclass.Action(cmd.Action) != actionclass.ActionProjectRouterStatus || h.ChatProjectRead == nil {
			respondError(w, 403, errInvalidRequest("invalid project read"))
			return
		}
		if ref, ok := h.ChatProjectRead(r.Context(), entry.authority); !ok || ref != cmd.Ref {
			respondError(w, 403, errInvalidRequest("project read revoked"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if entry.turnCheck != nil {
		if entry.authority.Actor.Role != actionclass.RoleRouter || entry.turnCheck(r.Context()) != nil {
			respondError(w, http.StatusForbidden, errInvalidRequest("project turn no longer authorized"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	decision := h.LocalAgentAuthority.Authorize(r.Context(), entry.authority)
	if !decision.Allowed || h.TargetExecutionRecheck(r.Context(), entry.authority) != nil {
		respondError(w, http.StatusForbidden, errInvalidRequest("project authorization revoked"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *HTTPHandler) consumeProjectPeerReceipt(cmd projectPeerCommand) (projectReceiptEntry, bool) {
	key := cmd.Receipt
	cmd.Receipt = ""
	data, err := json.Marshal(cmd)
	if err != nil || key == "" {
		return projectReceiptEntry{}, false
	}
	projectReceipts.Lock()
	defer projectReceipts.Unlock()
	entry, ok := projectReceipts.entries[key]
	if !ok || entry.handler != h || entry.command != string(data) || !entry.expires.After(time.Now()) {
		return projectReceiptEntry{}, false
	}
	delete(projectReceipts.entries, key)
	return entry, true
}
