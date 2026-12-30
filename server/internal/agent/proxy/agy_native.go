package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"mindfs/server/internal/agent/fold"
)

const agyEventMaxBytes = 2 << 20

type agyPostToolEvent struct {
	HookEventName      string  `json:"hookEventName"`
	ConversationID     string  `json:"conversationId"`
	RootConversationID string  `json:"rootConversationId"`
	LastUserInput      string  `json:"lastUserInput"`
	Error              *string `json:"error"`
	Result             string  `json:"result"`
	ToolCall           struct {
		Name string `json:"name"`
		ID   string `json:"id"`
		Args struct {
			CommandLine string `json:"CommandLine"`
		} `json:"args"`
	} `json:"toolCall"`
}

func (s *Server) handleAGYPostToolUse(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	result := ""
	defer func() {
		_ = json.NewEncoder(w).Encode(struct {
			OverwriteResult string `json:"overwriteResult,omitempty"`
		}{result})
	}()
	if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" || !s.AGYNativeEnabled() {
		return
	}
	s.mu.Lock()
	process := s.sessions[token]
	var revision uint64
	if process != nil {
		revision = process.agyConversationRevision
	}
	s.mu.Unlock()
	if process == nil || !process.agyNative {
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, agyEventMaxBytes+1))
	if err != nil || len(data) > agyEventMaxBytes || !utf8.Valid(data) || r.Context().Err() != nil {
		return
	}
	var e agyPostToolEvent
	if json.Unmarshal(data, &e) != nil || e.HookEventName != "PostToolUse" || !validConversationID(e.ConversationID) || e.ConversationID != e.RootConversationID {
		return
	}
	if strings.ContainsRune(e.Result, '\ufffd') || strings.ContainsRune(e.LastUserInput, '\ufffd') || strings.ContainsRune(e.ToolCall.Args.CommandLine, '\ufffd') {
		return
	}
	if strings.TrimSpace(e.LastUserInput) == "" || e.Error == nil || *e.Error != "" || e.ToolCall.Name != "run_command" || e.ToolCall.ID == "" || strings.TrimSpace(e.ToolCall.Args.CommandLine) == "" {
		return
	}
	const prefix = "Command exited with code 0.\n\nCommand output:\n"
	if !strings.HasPrefix(e.Result, prefix) {
		return
	}
	key := antigravityConversationStateKey(token, e.ConversationID)
	s.mu.Lock()
	st := s.sessions[key]
	s.mu.Unlock()
	if st == nil {
		return
	}
	process.foldMu.Lock()
	defer process.foldMu.Unlock()
	st.foldMu.Lock()
	defer st.foldMu.Unlock()
	s.mu.Lock()
	valid := s.sessions[token] == process && s.sessions[key] == st && st.transport == process && st.foldAllowed && process.agyConversationRevision == revision
	s.mu.Unlock()
	if !valid || !s.AGYNativeEnabled() || r.Context().Err() != nil {
		return
	}
	rt := s.harnessRuntimeFor(harnessAntigravity)
	command := e.ToolCall.Args.CommandLine
	// Any reference to this store is preserved, including repeated or partial reads.
	if !filepath.IsAbs(rt.archive.Dir()) || strings.Contains(command, rt.archive.Dir()) || strings.Contains(e.Result, fold.PointerMarker) {
		return
	}
	text := strings.TrimPrefix(e.Result, prefix)
	if len(e.Result) < rt.cfg.FirstForwardMinBytes {
		return
	}
	decision := fold.ClassifyFirstForward(text, e.LastUserInput, "Bash", command)
	if !decision.Safe {
		return
	}
	state := s.sessionFirstForward(key)
	if state == nil {
		return
	}
	for _, name := range state.ProtectedNames() {
		if strings.Contains(command, name) {
			return
		}
	}
	path := rt.archive.PathFor(e.Result)
	lines := strings.Count(e.Result, "\n")
	if !strings.HasSuffix(e.Result, "\n") {
		lines++
	}
	pointer := fold.RenderPointer(fold.PointerInput{
		ToolName: "run_command", Text: e.Result, ArchivePath: path,
		FirstForward: true, PathOnly: true, Category: decision.Category,
		Lines: lines, OriginalBytes: len(e.Result),
	})
	if len(e.Result)-len(pointer) < rt.cfg.FirstForwardMinSavings {
		return
	}
	if r.Context().Err() != nil || !s.AGYNativeEnabled() {
		return
	}
	path, err = rt.archive.Write(e.Result)
	if err != nil || r.Context().Err() != nil || !s.AGYNativeEnabled() {
		return
	}
	record := fold.FirstForwardRecord{
		TS: time.Now().Unix(), Name: filepath.Base(path), Category: decision.Category,
		OriginalBytes: len(e.Result), CompactBytes: len(pointer), Lines: lines,
	}
	state.Commit(fold.NewPointerCacheKey("run_command", command, []byte(e.Result)), fold.FirstForwardEntry{Record: record, Path: path, Literal: pointer})
	rt.archive.SweepProtectedLazy(time.Now(), s.referencedArchives)
	result = pointer
}
