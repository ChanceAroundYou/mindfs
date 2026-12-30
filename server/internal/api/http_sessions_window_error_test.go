package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

func TestSessionDetailPayloadAndHandlersPropagateWindowBlocksReadError(t *testing.T) {
	app, rootID, manager := newWindowTestApp(t)
	ctx := context.Background()
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "broken-blocks"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, created, "user", "hello", "claude", "", "", ""); err != nil {
		t.Fatal(err)
	}
	blocksPath := filepath.Join(manager.MetaDir(), "sessions", created.Key+".blocks.jsonl")
	if err := os.Mkdir(blocksPath, 0o700); err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{AppContext: app}
	_, err = h.sessionDetailPayload(ctx, &usecase.Service{Registry: app}, rootID, created.Key, 0, 0, 1, 0)
	if err == nil {
		t.Fatal("sessionDetailPayload returned success after blocks window read failed")
	}
	for _, route := range []struct {
		name string
		call func(http.ResponseWriter, *http.Request)
	}{
		{"get", h.handleSessionGet},
		{"sync", h.handleSessionSync},
	} {
		t.Run(route.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+created.Key+"?root="+rootID+"&latest=1", nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("key", created.Key)
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
			rec := httptest.NewRecorder()
			route.call(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
