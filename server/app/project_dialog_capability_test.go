package app

import (
	"errors"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/api"
	"mindfs/server/internal/kanban"
	"os"
	"strings"
	"testing"
)

func TestLCProjectClaudeCapability(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolACP, Command: "unused"}}})
	defer pool.CloseAll()
	m := newWorkspaceManager(t.Context(), sharedServices{pool: pool})
	src := newProjectDialogReadGrantSource(m, kanban.NewService(nil)).(*projectDialogReadGrantSource)
	_, err := src.resolveCapability(t.Context(), kanban.ProjectDialogReadGrantRequest{Adapter: "claude"})
	if err == nil || !strings.Contains(err.Error(), "protocol") {
		t.Fatalf("expected workspace protocol rejection, got %v", err)
	}

	ws := &api.AppContext{Agents: pool, AccountDir: t.TempDir()}
	svc := kanban.NewService(ws)
	svc.SetRouterConfig(kanban.RouterConfig{Agent: "claude"})
	src = newProjectDialogReadGrantSource(m, svc).(*projectDialogReadGrantSource)
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	req := kanban.ProjectDialogReadGrantRequest{Adapter: "claude", ProjectID: "proj", ContextKey: kanban.ProjectMainContextKey, RootPath: t.TempDir()}
	for _, tc := range []struct{ adapter, command, reason string }{
		{"other", cli, "unsupported adapter"}, {"claude", "", "command missing"}, {"claude", cli, "live session evidence"}, {"claude", cli + ".missing", "executable unavailable"},
	} {
		pool.UpdateConfig(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK, Command: tc.command}}})
		req.Adapter = tc.adapter
		cap, err := src.resolveCapability(t.Context(), req)
		if cap.Verified || !errors.Is(err, kanban.ErrRouterReadCapabilityUnverified) || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("want %q, got %+v %v", tc.reason, cap, err)
		}
	}
}
