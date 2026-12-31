package app

import (
	"errors"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/api"
	"mindfs/server/internal/mindfs"
	"os"
	"strings"
	"testing"
)

func TestLCProjectClaudeCapability(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolACP, Command: "unused"}}})
	defer pool.CloseAll()
	m := newWorkspaceManager(t.Context(), sharedServices{pool: pool})
	src := newProjectDialogReadGrantSource(m, mindfs.NewService(nil)).(*projectDialogReadGrantSource)
	_, err := src.resolveCapability(t.Context(), mindfs.ProjectDialogReadGrantRequest{Adapter: "claude"})
	if err == nil || !strings.Contains(err.Error(), "protocol") {
		t.Fatalf("expected workspace protocol rejection, got %v", err)
	}

	ws := &api.AppContext{Agents: pool, AccountDir: t.TempDir()}
	svc := mindfs.NewService(ws)
	svc.SetRouterConfig(mindfs.RouterConfig{Agent: "claude"})
	src = newProjectDialogReadGrantSource(m, svc).(*projectDialogReadGrantSource)
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	req := mindfs.ProjectDialogReadGrantRequest{Adapter: "claude", ProjectID: "proj", ContextKey: mindfs.ProjectMainContextKey, RootPath: t.TempDir()}
	for _, tc := range []struct{ adapter, command, reason string }{
		{"other", cli, "unsupported adapter"}, {"claude", "", "command missing"}, {"claude", cli, "live session evidence"}, {"claude", cli + ".missing", "executable unavailable"},
	} {
		pool.UpdateConfig(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK, Command: tc.command}}})
		req.Adapter = tc.adapter
		cap, err := src.resolveCapability(t.Context(), req)
		if cap.Verified || !errors.Is(err, mindfs.ErrRouterReadCapabilityUnverified) || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("want %q, got %+v %v", tc.reason, cap, err)
		}
	}
}
