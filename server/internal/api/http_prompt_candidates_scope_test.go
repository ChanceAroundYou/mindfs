package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/api/usecase"
)

// A remote root need not exist on the control server: prompts belong to the
// authenticated account, while the candidate registry may already be cached.
func TestPromptCandidatesUseAccountStoreAcrossRemoteRoots(t *testing.T) {
	a := &HTTPHandler{AppContext: &AppContext{AccountDir: t.TempDir()}}
	b := &HTTPHandler{AppContext: &AppContext{AccountDir: t.TempDir()}}
	write := func(h *HTTPHandler, method, text string) {
		t.Helper()
		rec := httptest.NewRecorder()
		body, _ := json.Marshal(map[string]string{"text": text})
		req := httptest.NewRequest(method, "/api/prompts", strings.NewReader(string(body)))
		if method == http.MethodPost {
			h.handlePromptSave(rec, req)
		} else {
			h.handlePromptDelete(rec, req)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, rec.Code, rec.Body.String())
		}
	}
	search := func(h *HTTPHandler, root string) []usecase.CandidateItem {
		t.Helper()
		rec := httptest.NewRecorder()
		h.handleCandidates(rec, httptest.NewRequest(http.MethodGet, "/api/candidates?type=prompt&root="+root, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("search: %d %s", rec.Code, rec.Body.String())
		}
		var items []usecase.CandidateItem
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		return items
	}
	if got := search(a, "remote-one"); len(got) != 0 {
		t.Fatalf("initial candidates: %+v", got)
	}
	write(a, http.MethodPost, "shared prompt")
	if got := search(a, "remote-two"); len(got) != 1 || got[0].Name != "shared prompt" || got[0].Type != usecase.CandidateTypePrompt {
		t.Fatalf("remote candidates: %+v", got)
	}
	if got := search(b, "remote-two"); len(got) != 0 {
		t.Fatalf("account leaked: %+v", got)
	}
	write(b, http.MethodPost, "other prompt")
	write(a, http.MethodDelete, "shared prompt")
	if got := search(a, "remote-one"); len(got) != 0 {
		t.Fatalf("deleted prompt remained: %+v", got)
	}
	if got := search(b, "remote-one"); len(got) != 1 || got[0].Name != "other prompt" {
		t.Fatalf("other account changed: %+v", got)
	}
}
