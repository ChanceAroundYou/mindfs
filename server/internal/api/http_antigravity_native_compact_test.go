package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/proxy"
)

func TestAntigravityNativeCompactRouteRegisteredAndUnavailable(t *testing.T) {
	h := newContextSavingHandler(t).Routes()
	get := httptest.NewRecorder()
	h.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/agents/antigravity/native-compact", nil))
	if get.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s, want 200", get.Code, get.Body.String())
	}
	if got := strings.TrimSpace(get.Body.String()); got != `{"available":false,"enabled":false}` {
		t.Fatalf("GET body = %s", got)
	}
	put := httptest.NewRecorder()
	h.ServeHTTP(put, httptest.NewRequest(http.MethodPut, "/api/agents/antigravity/native-compact", strings.NewReader(`{"enabled":true}`)))
	if put.Code < 400 {
		t.Fatalf("PUT without capability status = %d body=%s, want non-2xx", put.Code, put.Body.String())
	}
}

func TestAntigravityNativeCompactPutRejectsInvalidObjects(t *testing.T) {
	h := newContextSavingHandler(t).Routes()
	invalidBodies := []string{
		"", "null", "[]", "{}", `{"enabled":null}`, `{"enabled":"true"}`,
		`{"enabled":true,"extra":1}`, `{"enabled":true,"enabled":false}`, `{"enabled":true} {}`, `{"enabled":true} trailing`,
		"{\"enabled\":true," + strings.Repeat(" ", int(maxAGYNativeCompactRequestBytes)) + "}",
	}
	for _, body := range invalidBodies {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/agents/antigravity/native-compact", strings.NewReader(body)))
		if response.Code != http.StatusBadRequest {
			t.Errorf("body %q status = %d, want 400 (body=%s)", body, response.Code, response.Body.String())
		}
	}
}

func TestAntigravityNativeCompactSettingRoundTrip(t *testing.T) {
	pool := agent.NewPoolWithOptions(agent.Config{}, agent.PoolOptions{
		LiveCompactMode:       proxy.LiveCompactOn,
		LiveCompactArchiveDir: t.TempDir(),
	})
	t.Cleanup(pool.CloseAll)
	handler := (&HTTPHandler{AppContext: &AppContext{Agents: pool}}).Routes()
	get := func() (int, map[string]bool) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/agents/antigravity/native-compact", nil))
		var payload map[string]bool
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET: %v body=%s", err, response.Body.String())
		}
		return response.Code, payload
	}
	status, initial := get()
	if status != http.StatusOK || !initial["available"] || !initial["enabled"] {
		t.Fatalf("initial setting = %d %+v", status, initial)
	}
	put := httptest.NewRecorder()
	handler.ServeHTTP(put, httptest.NewRequest(http.MethodPut, "/api/agents/antigravity/native-compact", strings.NewReader(`{"enabled":false}`)))
	if put.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", put.Code, put.Body.String())
	}
	status, after := get()
	if status != http.StatusOK || !after["available"] || after["enabled"] {
		t.Fatalf("setting after PUT = %d %+v", status, after)
	}
}

func TestAntigravityNativeCompactSettingErrorsDoNotExposePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "antigravity"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "antigravity", "native-compact.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPoolWithOptions(agent.Config{}, agent.PoolOptions{
		LiveCompactMode:       proxy.LiveCompactOn,
		LiveCompactArchiveDir: dir,
	})
	t.Cleanup(pool.CloseAll)
	handler := (&HTTPHandler{AppContext: &AppContext{Agents: pool}}).Routes()
	bad := httptest.NewRecorder()
	handler.ServeHTTP(bad, httptest.NewRequest(http.MethodGet, "/api/agents/antigravity/native-compact", nil))
	if bad.Code < 500 {
		t.Fatalf("GET status = %d body=%s, want 5xx", bad.Code, bad.Body.String())
	}
	if strings.Contains(bad.Body.String(), dir) {
		t.Fatalf("GET leaked setting path: %s", bad.Body.String())
	}
	put := httptest.NewRecorder()
	handler.ServeHTTP(put, httptest.NewRequest(http.MethodPut, "/api/agents/antigravity/native-compact", strings.NewReader(`{"enabled":false}`)))
	if put.Code != http.StatusOK {
		t.Fatalf("PUT could not replace malformed setting: %d %s", put.Code, put.Body.String())
	}
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/agents/antigravity/native-compact", nil))
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"enabled":false`) {
		t.Fatalf("GET after replacement = %d %s", get.Code, get.Body.String())
	}
}
