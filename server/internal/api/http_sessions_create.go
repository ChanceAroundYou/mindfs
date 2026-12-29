package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

// CUSTOM(M2): POST /api/sessions is the agent-facing session-creation endpoint.
// It complements the WebSocket session.create flow with an HTTP seam the local
// agent gateway (and the mindfs CLI) can call without a WS connection.

type createSessionHTTPRequest struct {
	RootID       string `json:"root_id"`
	Agent        string `json:"agent"`
	Model        string `json:"model,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Name         string `json:"name,omitempty"`
	WorktreeMode string `json:"worktree_mode,omitempty"`
	Branch       string `json:"branch,omitempty"`
}

type createSessionHTTPResponse struct {
	SessionKey string `json:"session_key"`
	RootID     string `json:"root_id"`
	Name       string `json:"name"`
	Agent      string `json:"agent"`
	Model      string `json:"model,omitempty"`
}

func (h *HTTPHandler) handleSessionCreate(w http.ResponseWriter, r *http.Request) {
	if h.AppContext == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("app context not available"))
		return
	}
	var req createSessionHTTPRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		respondError(w, http.StatusBadRequest, errInvalidRequest("one JSON object required"))
		return
	}
	req.RootID = strings.TrimSpace(req.RootID)
	req.Agent = strings.TrimSpace(req.Agent)
	if req.RootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id required"))
		return
	}
	if req.Agent == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("agent required"))
		return
	}
	if !h.agentKnown(req.Agent) {
		respondError(w, http.StatusBadRequest, errInvalidRequest("unknown agent: "+req.Agent))
		return
	}
	if _, err := h.AppContext.GetRoot(req.RootID); err != nil {
		respondError(w, http.StatusNotFound, errInvalidRequest("root not found"))
		return
	}

	uc := h.service()
	created, err := uc.CreateSession(r.Context(), usecase.CreateSessionInput{
		RootID: req.RootID,
		Input: session.CreateInput{
			Type:     session.TypeChat,
			Agent:    req.Agent,
			Model:    strings.TrimSpace(req.Model),
			Name:     strings.TrimSpace(req.Name),
			PlanMode: strings.EqualFold(strings.TrimSpace(req.Mode), "plan"),
		},
	})
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}

	if mode := strings.TrimSpace(req.WorktreeMode); mode != "" {
		if updated, wtErr := h.applyCreateWorktree(r, req.RootID, created, mode, strings.TrimSpace(req.Branch)); wtErr != nil {
			if manager, mgrErr := h.AppContext.GetSessionManager(req.RootID); mgrErr == nil {
				_ = manager.Delete(r.Context(), created.Key)
			}
			respondError(w, http.StatusInternalServerError, wtErr)
			return
		} else if updated != nil {
			created = updated
		}
	}

	h.AppContext.BroadcastSessionCreated(req.RootID, created)
	respondJSON(w, http.StatusCreated, createSessionHTTPResponse{
		SessionKey: created.Key,
		RootID:     req.RootID,
		Name:       created.Name,
		Agent:      req.Agent,
		Model:      created.Model,
	})
}

// agentKnown reports whether the agent name is one the node can run. It accepts
// any installed or configured agent so create fails fast on typos rather than
// producing a dead session.
func (h *HTTPHandler) agentKnown(name string) bool {
	prober := h.AppContext.GetProber()
	if prober == nil {
		return true
	}
	for _, status := range prober.GetAllStatuses() {
		if strings.EqualFold(strings.TrimSpace(status.Name), name) && status.Installed {
			return true
		}
	}
	for _, status := range prober.GetConfiguredStatuses() {
		if strings.EqualFold(strings.TrimSpace(status.Name), name) {
			return true
		}
	}
	return false
}

func (h *HTTPHandler) applyCreateWorktree(r *http.Request, rootID string, created *session.Session, mode, branch string) (*session.Session, error) {
	wt, err := h.AppContext.CreateSessionWorktree(r.Context(), rootID, mode, branch)
	if err != nil {
		return nil, err
	}
	manager, err := h.AppContext.GetSessionManager(rootID)
	if err != nil {
		return nil, err
	}
	resolvedBranch := branch
	head := ""
	if root, rootErr := h.AppContext.GetRoot(rootID); rootErr == nil {
		if match, ok := resolveRelatedWorktree(r.Context(), root, wt.Path); ok {
			resolvedBranch = match.Branch
			head = match.Head
		}
	}
	if _, err := manager.RecordRelatedWorktree(r.Context(), created.Key, rootID, wt.Path, resolvedBranch, head); err != nil {
		return nil, err
	}
	updated, err := manager.Get(r.Context(), created.Key, 0)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// sessionStructuredMessage is one row of the structured message read endpoint.
type sessionStructuredMessage struct {
	Seq       int                     `json:"seq"`
	Role      string                  `json:"role"`
	Agent     string                  `json:"agent,omitempty"`
	Sender    *session.ExchangeSender `json:"sender,omitempty"`
	Text      string                  `json:"text"`
	Timestamp time.Time               `json:"timestamp"`
}

type sessionMessagesHTTPResponse struct {
	RootID         string                     `json:"root_id"`
	SessionKey     string                     `json:"session_key"`
	TotalExchanges int                        `json:"total_exchanges"`
	Truncated      bool                       `json:"truncated"`
	Messages       []sessionStructuredMessage `json:"messages"`
}

const (
	messagesDefaultTail     = 10
	messagesMaxTail         = 200
	messagesDefaultMaxChars = 16000
	messagesMaxChars        = 200000
)

// CUSTOM(M2): GET /api/sessions/{key}/messages returns a flat, agent-friendly
// transcript read straight from the authoritative block stream. It differs from
// the browser session-detail payload (blocks/aux/window budget) by collapsing
// each exchange into one text row and applying a tail + char budget.
func (h *HTTPHandler) handleSessionMessagesGet(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	if key == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("session key required"))
		return
	}
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root required"))
		return
	}
	tail, err := queryIntInRange(r, "tail", messagesDefaultTail, 1, messagesMaxTail)
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	maxChars, err := queryIntInRange(r, "max_chars", messagesDefaultMaxChars, 1, messagesMaxChars)
	if err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}

	uc := h.service()
	current, _, err := uc.GetSession(r.Context(), usecase.GetSessionInput{RootID: rootID, Key: key})
	if err != nil || current == nil {
		respondError(w, http.StatusNotFound, errInvalidRequest("session not found"))
		return
	}

	seqs := make(map[int]bool, len(current.Exchanges))
	for _, ex := range current.Exchanges {
		seqs[ex.Seq] = true
	}
	blocksBySeq, err := uc.GetSessionBlocksWindow(r.Context(), usecase.GetSessionBlocksWindowInput{
		RootID:    rootID,
		Key:       key,
		Seqs:      seqs,
		Exchanges: current.Exchanges,
	})
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}

	resp := sessionMessagesHTTPResponse{
		RootID:         rootID,
		SessionKey:     key,
		TotalExchanges: len(current.Exchanges),
		Messages:       []sessionStructuredMessage{},
	}
	if len(current.Exchanges) > tail {
		resp.Truncated = true
	}
	// Tail slice: newest `tail` exchanges, preserving chronological order.
	start := len(current.Exchanges) - tail
	if start < 0 {
		start = 0
	}
	rows := current.Exchanges[start:]
	rowsBySeq := make(map[int]session.Exchange, len(rows))
	for _, ex := range rows {
		rowsBySeq[ex.Seq] = ex
	}

	// Char budget: walk newest → oldest until adding the next row would overflow;
	// mark truncated when anything is dropped for length.
	budget := maxChars
	keep := make([]sessionStructuredMessage, 0, len(rows))
	totalChars := 0
	for i := len(rows) - 1; i >= 0; i-- {
		ex := rows[i]
		text := exchangeText(ex, blocksBySeq[ex.Seq])
		if totalChars+len(text) > budget && len(keep) > 0 {
			resp.Truncated = true
			break
		}
		keep = append(keep, sessionStructuredMessage{
			Seq:       ex.Seq,
			Role:      ex.Role,
			Agent:     exchangeAgent(ex),
			Sender:    ex.Sender,
			Text:      text,
			Timestamp: ex.Timestamp,
		})
		totalChars += len(text)
	}
	// Reverse back to chronological order.
	for l, rr := 0, len(keep)-1; l < rr; l, rr = l+1, rr-1 {
		keep[l], keep[rr] = keep[rr], keep[l]
	}
	resp.Messages = keep
	respondJSON(w, http.StatusOK, resp)
}

// exchangeText joins this exchange's text blocks; falls back to the legacy
// content column (older rows keep正文 there) when the block stream has none.
func exchangeText(ex session.Exchange, blocks []session.Block) string {
	var b strings.Builder
	var additions []session.Block
	for _, block := range blocks {
		if block.SteerQueueID != "" {
			additions = append(additions, block)
			continue
		}
		if block.Type == session.BlockTypeText {
			b.WriteString(block.Text)
		}
	}
	base := b.String()
	if base == "" {
		base = ex.LegacyContent
	}
	b.Reset()
	b.WriteString(base)
	for _, block := range additions {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		if block.SteerStatus == "sent" {
			b.WriteString("[handed to Claude SDK; delivery unconfirmed] ")
		} else if block.SteerStatus == "agy_sent" {
			b.WriteString("[handed to AGY; delivery unconfirmed] ")
		} else {
			b.WriteString("[in-turn addition] ")
		}
		b.WriteString(strings.TrimPrefix(block.Text, "\n\n"))
	}
	return b.String()
}

func exchangeAgent(ex session.Exchange) string {
	if strings.TrimSpace(ex.Agent) != "" {
		return ex.Agent
	}
	return ex.Source
}

func queryIntInRange(r *http.Request, name string, def, min, max int) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errInvalidRequest(name + " must be an integer")
	}
	if n < min || n > max {
		return 0, errInvalidRequest(name + " out of range")
	}
	return n, nil
}
