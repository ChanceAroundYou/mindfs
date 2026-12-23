package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"

	"github.com/go-chi/chi/v5"
)

type runPreview struct {
	Name    string    `json:"name"`
	Updated time.Time `json:"updated_at"`
	Text    string    `json:"text"`
}

// Only the run's own bindings can supply keys. A missing session must not
// prevent other choices from loading.
func (h *HTTPHandler) handleRunSessionPreviews(w http.ResponseWriter, r *http.Request) {
	_, store, root, ok := h.taskWorkflowStore(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	run, err := store.RunflowByID(ctx, r.URL.Query().Get("run_id"))
	if err != nil || run == nil || run.TaskID != chi.URLParam(r, "id") {
		http.NotFound(w, r)
		return
	}
	rows, err := store.WorkflowNodesWithHistory(ctx, run.ID)
	if err != nil {
		respondError(w, 500, err)
		return
	}
	previews := map[string]runPreview{}
	seen := map[string]bool{}
	for _, row := range rows {
		for _, key := range append(row.SessionHistory, row.SessionKey) {
			if ctx.Err() != nil {
				return
			}
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			if preview, ok := h.runSessionPreview(ctx, root, key); ok {
				previews[key] = preview
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, 200, map[string]any{"previews": previews})
}

func (h *HTTPHandler) runSessionPreview(ctx context.Context, root, key string) (runPreview, bool) {
	item, _, err := h.service().GetSession(ctx, usecase.GetSessionInput{RootID: root, Key: key, Latest: 8})
	if err != nil || item == nil {
		return runPreview{}, false
	}
	seqs := map[int]bool{}
	for _, ex := range item.Exchanges {
		seqs[ex.Seq] = true
	}
	var blocks map[int][]session.Block
	if len(seqs) > 0 {
		blocks, _ = h.service().GetSessionBlocksWindow(ctx, usecase.GetSessionBlocksWindowInput{RootID: root, Key: key, Seqs: seqs})
	}
	return runPreview{item.Name, item.UpdatedAt, previewMessage(item.Exchanges, blocks)}, true
}

func previewMessage(exchanges []session.Exchange, blocks map[int][]session.Block) string {
	for i := len(exchanges) - 1; i >= 0; i-- {
		ex := exchanges[i]
		if ex.Role != "user" && ex.Role != "agent" && ex.Role != "assistant" {
			continue
		}
		var parts []string
		for _, b := range blocks[ex.Seq] {
			if b.Type == session.BlockTypeText {
				parts = append(parts, b.Text)
			}
		}
		if len(blocks[ex.Seq]) == 0 {
			parts = append(parts, ex.LegacyContent)
		}
		text := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
		if text != "" {
			n := 0
			for i := range text {
				if n == 160 {
					return text[:i] + "…"
				}
				n++
			}
			return text
		}
	}
	return ""
}
