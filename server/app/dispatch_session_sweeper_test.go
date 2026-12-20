package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestSweepDispatchSessionsPurgesOnlyExpiredDispatch(t *testing.T) {
	project := t.TempDir()
	registryPath := filepath.Join(t.TempDir(), "registry.json")
	rootJSON, _ := json.Marshal(project)
	payload := `{"dirs":[{"id":"proj","name":"proj","root_path":` + string(rootJSON) + `}],"order":["proj"]}`
	if err := os.WriteFile(registryPath, []byte(payload), 0o644); err != nil {
		t.Fatalf("write registry: %v", err)
	}
	registry := fs.NewRegistry(registryPath)
	if err := registry.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	appCtx := &api.AppContext{Dirs: registry}
	manager, err := appCtx.GetSessionManager("proj")
	if err != nil {
		t.Fatalf("session manager: %v", err)
	}
	ctx := context.Background()
	dispatch, err := manager.Create(ctx, session.CreateInput{Type: session.TypeDispatch, Name: "dispatch-old"})
	if err != nil {
		t.Fatalf("create dispatch: %v", err)
	}
	chat, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "普通会话"})
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}

	sweepDispatchSessionsBefore(ctx, appCtx, time.Now().Add(time.Hour))

	if _, err := manager.Get(ctx, dispatch.Key, 0); err == nil {
		t.Fatal("expired dispatch session survived the sweep")
	}
	if _, err := manager.Get(ctx, chat.Key, 0); err != nil {
		t.Fatalf("visible session was swept: %v", err)
	}
}

func TestSweepDispatchSessionsToleratesEmptyContext(t *testing.T) {
	sweepDispatchSessionsBefore(context.Background(), nil, time.Now())
	sweepDispatchSessionsBefore(context.Background(), &api.AppContext{}, time.Now())
}
