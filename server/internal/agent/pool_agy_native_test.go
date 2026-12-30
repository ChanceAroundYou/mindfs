package agent

import (
	"context"
	"encoding/json"
	"errors"
	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/proxy"
	"mindfs/server/internal/agent/types"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func agyHookFixture(t *testing.T, cli string) (string, string) {
	t.Helper()
	p := &Pool{}
	dir, err := p.agyNativeHookDir(cli)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	contents, err := os.ReadFile(filepath.Join(dir, ".agents", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]struct {
		PostToolUse []struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"PostToolUse"`
	}
	if err := json.Unmarshal(contents, &cfg); err != nil {
		t.Fatal(err)
	}
	hooks := cfg["mindfs-live-compact"].PostToolUse
	if len(hooks) != 1 || hooks[0].Matcher != "run_command" || len(hooks[0].Hooks) != 1 || hooks[0].Hooks[0].Type != "command" || hooks[0].Hooks[0].Timeout != 5 {
		t.Fatalf("hooks = %s", contents)
	}
	entries, err := os.ReadDir(filepath.Join(dir, ".agents"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected files: %v %v", entries, err)
	}
	return dir, hooks[0].Hooks[0].Command
}

func TestAGYNativeHookConfiguration(t *testing.T) {
	cli := filepath.Join(t.TempDir(), "mindfs quoted bin")
	_, command := agyHookFixture(t, cli)
	if command != shellQuote(cli)+" --internal-agy-compact" {
		t.Fatalf("command = %q", command)
	}
}

func TestAGYNativeHookPrivateAndQuoted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell and permissions")
	}
	cli := filepath.Join(t.TempDir(), "mindfs 'quoted' bin")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nprintf '%s' \"$1\""), 0700); err != nil {
		t.Fatal(err)
	}
	dir, command := agyHookFixture(t, cli)
	stat, err := os.Stat(dir)
	if err != nil || stat.Mode().Perm() != 0700 {
		t.Fatalf("directory permissions: %v %v", stat, err)
	}
	out, err := exec.Command("sh", "-c", command).Output()
	if err != nil || string(out) != "--internal-agy-compact" {
		t.Fatalf("command output %q: %v", out, err)
	}
}

func clearAGYInheritedEnv(t *testing.T) {
	t.Helper()
	t.Setenv("AGY_LLM_GATEWAY_URL", "")
	t.Setenv("AGY_LLM_GATEWAY_PROXY_URL", "")
}

func TestAGYNativeEligibility(t *testing.T) {
	clearAGYInheritedEnv(t)
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want bool
	}{
		{"normal", nil, []string{"acp"}, true},
		{"network proxy", map[string]string{"HTTPS_PROXY": "http://example"}, nil, true},
		{"gateway", map[string]string{"AGY_LLM_GATEWAY_URL": "https://example"}, nil, false},
		{"proxy", map[string]string{"AGY_LLM_GATEWAY_PROXY_URL": "http://example"}, nil, false},
		{"sandbox", nil, []string{"acp", "--sandbox"}, false},
		{"customizations disabled", nil, []string{"acp", "--include-default-customizations=false"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agyNativeEligible(tc.env, tc.args); got != tc.want {
				t.Fatalf("eligible = %v", got)
			}
		})
	}
	t.Setenv("AGY_LLM_GATEWAY_URL", "https://inherited")
	if agyNativeEligible(nil, nil) {
		t.Fatal("inherited gateway ignored")
	}
	if !agyNativeEligible(map[string]string{"AGY_LLM_GATEWAY_URL": ""}, nil) {
		t.Fatal("explicit empty override ignored")
	}
	if strings.Contains(shellQuote("a'b"), "\n") {
		t.Fatal("bad quoting")
	}
}

type agyNativeSession struct {
	types.Session
	id string
}

func (s *agyNativeSession) SessionID() string { return s.id }
func (s *agyNativeSession) Close() error      { return nil }

func TestAGYNativeDedicatedProbeAndFailure(t *testing.T) {
	clearAGYInheritedEnv(t)
	ps, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{Mode: proxy.LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()
	p := newWorkerBoundaryTestPool(t, Definition{Name: "antigravity", Protocol: ProtocolACP, Command: "agy", Args: []string{"acp"}})
	p.compactProxy = ps
	defer p.CloseAll()
	p.antigravityProxyBindings = map[string]string{"antigravity": "shared"}
	var tokens []string
	p.openACPSession = func(_ context.Context, opts acp.OpenOptions) (types.Session, error) {
		token := opts.Env["MINDFS_AGY_COMPACT_TOKEN"]
		if !ps.IsAGYNative(token) || opts.Env["MINDFS_AGY_COMPACT_PORT"] == "" || len(opts.Args) != 3 || opts.Args[1] != "--add-dir" {
			t.Fatalf("native options: %#v", opts)
		}
		tokens = append(tokens, token)
		if opts.SessionKey == "failed" {
			return nil, errors.New("failed")
		}
		return &agyNativeSession{id: opts.SessionKey}, nil
	}
	for _, input := range []types.OpenSessionInput{{SessionKey: "probe", AgentName: "antigravity", Probe: true, SessionChannel: "channel"}, {SessionKey: "user", AgentName: "antigravity", SessionChannel: "channel"}} {
		if _, err := p.GetOrCreate(context.Background(), input); err != nil {
			t.Fatal(err)
		}
		entry := p.sessions[input.SessionKey]
		if entry.compactRestricted != input.Probe {
			t.Fatalf("%s restricted = %v", input.SessionKey, entry.compactRestricted)
		}
	}
	if tokens[0] == tokens[1] || p.antigravityProxyBindings["antigravity"] != "shared" {
		t.Fatal("dedicated token affected another process")
	}
	if _, err := p.GetOrCreate(context.Background(), types.OpenSessionInput{SessionKey: "failed", AgentName: "antigravity", SessionChannel: "channel"}); err == nil {
		t.Fatal("expected failure")
	}
	if ps.IsAGYNative(tokens[2]) || p.pendingProxyTokens["failed"] != "" {
		t.Fatal("failed token leaked")
	}
	p.Close("user")
	if ps.IsAGYNative(tokens[1]) {
		t.Fatal("closed dedicated token leaked")
	}
}

func TestAGYDedicatedGatewayHasIndependentBinding(t *testing.T) {
	clearAGYInheritedEnv(t)
	ps, err := proxy.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()
	p := &Pool{compactProxy: ps, pendingProxyTokens: map[string]string{}, antigravityProxyBindings: map[string]string{"antigravity": "shared"}}
	env := p.antigravityCompactProxyEnvForProcess("antigravity", "dedicated", map[string]string{"AGY_LLM_GATEWAY_URL": "https://gateway.example"}, false, true)
	if !strings.Contains(env["AGY_LLM_GATEWAY_URL"], "/p/") || p.pendingProxyTokens["dedicated"] == "" || p.antigravityProxyBindings["antigravity"] != "shared" {
		t.Fatalf("gateway binding: %v", env)
	}
}

func TestAGYIdleReleaseRestoresConflictingOwner(t *testing.T) {
	ps, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{Mode: proxy.LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()
	ps.RegisterAGYNative("shared-token")
	now := time.Now()
	a := &sessionEntry{sessionKey: "a", agentName: "antigravity", protocol: ProtocolACP, session: &agyNativeSession{}, proxyToken: "shared-token", conversationID: "same", lastUsedAt: now.Add(-time.Hour), compactRestricted: true}
	b := &sessionEntry{sessionKey: "b", agentName: "antigravity", protocol: ProtocolACP, session: &agyNativeSession{}, proxyToken: "shared-token", conversationID: "same", lastUsedAt: now}
	p := &Pool{compactProxy: ps, sessions: map[string]*sessionEntry{"a": a, "b": b}, runtimeLocks: map[runtimeGroup]*runtimeLock{}}
	p.syncCompactLocked(a, nil)
	if ps.SessionFoldAllowed("shared-token\x00same") {
		t.Fatal("conflict must not fold")
	}
	if got := p.ReleaseIdleSessions(time.Minute, now); got != 1 {
		t.Fatalf("released %d", got)
	}
	if !ps.ConversationBound("shared-token", "same", "b") || !ps.SessionFoldAllowed("shared-token\x00same") {
		t.Fatal("survivor was not restored")
	}
}

func TestAGYNativeOnlyAGYACP(t *testing.T) {
	for _, tc := range []struct {
		command string
		args    []string
		want    bool
	}{
		{"agy", []string{"acp"}, true}, {"/opt/bin/agy.exe", []string{"acp"}, true},
		{"wrapper", []string{"acp"}, false}, {"agy", []string{"other"}, false}, {"agy", nil, false},
	} {
		if got := agyNativeCommand(tc.command, tc.args); got != tc.want {
			t.Fatalf("%s %v: %v", tc.command, tc.args, got)
		}
	}
}

func TestAGYHookCleanupPreservesUnexpectedFiles(t *testing.T) {
	p := &Pool{}
	dir, err := p.agyNativeHookDir("/bin/mindfs")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	extra := filepath.Join(dir, ".agents", "other")
	if err := os.WriteFile(extra, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	removeAGYHookDir(dir)
	if _, err := os.Stat(extra); err != nil {
		t.Fatalf("unexpected file removed: %v", err)
	}
}

func TestAGYGatewayInheritedProxyKeepsRoute(t *testing.T) {
	t.Setenv("AGY_LLM_GATEWAY_PROXY_URL", "http://proxy.example")
	ps, err := proxy.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()
	p := &Pool{compactProxy: ps, pendingProxyTokens: map[string]string{}}
	env := map[string]string{"AGY_LLM_GATEWAY_URL": "https://gateway.example"}
	got := p.antigravityCompactProxyEnvForProcess("antigravity", "one", env, false, true)
	if got["AGY_LLM_GATEWAY_URL"] != env["AGY_LLM_GATEWAY_URL"] || len(p.pendingProxyTokens) != 0 {
		t.Fatal("inherited proxy route changed")
	}
	env["AGY_LLM_GATEWAY_PROXY_URL"] = ""
	got = p.antigravityCompactProxyEnvForProcess("antigravity", "two", env, false, true)
	if !strings.Contains(got["AGY_LLM_GATEWAY_URL"], "/p/") {
		t.Fatal("explicit empty override ignored")
	}
}
