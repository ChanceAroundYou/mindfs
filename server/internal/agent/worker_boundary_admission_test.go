package agent

import (
	"context"
	"errors"
	"sync"
	"testing"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	agenttypes "mindfs/server/internal/agent/types"
)

type workerBoundaryFakeSession struct {
	agenttypes.Session
	mu     sync.Mutex
	closes int
}

func (s *workerBoundaryFakeSession) Close() error {
	s.mu.Lock()
	s.closes++
	s.mu.Unlock()
	return nil
}

func (s *workerBoundaryFakeSession) closeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes
}

func newWorkerBoundaryTestPool(t *testing.T, agents ...Definition) *Pool {
	t.Helper()
	return &Pool{
		cfg:                Config{Agents: agents},
		sessions:           make(map[string]*sessionEntry),
		runtimeEnv:         make(map[string]map[string]string),
		pendingProxyTokens: make(map[string]string),
		runtimeLocks:       make(map[runtimeGroup]*runtimeLock),
		workerGate:         agenttypes.NewWorkerGate(),
	}
}

func TestLCWorkerBoundaryAdmissionMatrixAndUnmanaged(t *testing.T) {
	f := newWorkerBoundaryFixture(t)
	p := newWorkerBoundaryTestPool(t,
		Definition{Name: "claude", Protocol: ProtocolClaudeSDK},
		Definition{Name: "codex", Protocol: ProtocolCodexSDK},
		Definition{Name: "dsh", Protocol: ProtocolACP},
		Definition{Name: "antigravity", Protocol: ProtocolACP},
	)
	var mu sync.Mutex
	var claudeOptions []claude.OpenOptions
	var codexOptions []codex.OpenOptions
	acpCalls := 0
	fakeSessions := map[string]*workerBoundaryFakeSession{}
	p.openClaudeSession = func(_ context.Context, opts claude.OpenOptions) (agenttypes.Session, error) {
		mu.Lock()
		claudeOptions = append(claudeOptions, opts)
		fakeSessions[opts.SessionKey] = &workerBoundaryFakeSession{}
		sess := fakeSessions[opts.SessionKey]
		mu.Unlock()
		return sess, nil
	}
	p.openCodexSession = func(_ context.Context, opts codex.OpenOptions) (agenttypes.Session, error) {
		mu.Lock()
		codexOptions = append(codexOptions, opts)
		fakeSessions[opts.SessionKey] = &workerBoundaryFakeSession{}
		sess := fakeSessions[opts.SessionKey]
		mu.Unlock()
		return sess, nil
	}
	p.openACPSession = func(_ context.Context, opts acp.OpenOptions) (agenttypes.Session, error) {
		mu.Lock()
		acpCalls++
		fakeSessions[opts.SessionKey] = &workerBoundaryFakeSession{}
		sess := fakeSessions[opts.SessionKey]
		mu.Unlock()
		return sess, nil
	}
	ctx := context.Background()

	claudeIn := agenttypes.OpenSessionInput{
		SessionKey:     "claude-ro",
		AgentName:      "claude",
		RootPath:       f.workspace,
		WorkerBoundary: ptrWorkerBoundary(f.boundary("del-claude", agenttypes.WorkerDutyReadOnly)),
	}
	if _, err := p.GetOrCreate(ctx, claudeIn); err != nil {
		t.Fatalf("claude read-only admission failed: %v", err)
	}
	mu.Lock()
	claudeOpt := claudeOptions[len(claudeOptions)-1]
	mu.Unlock()
	if claudeOpt.WorkerLease == nil || claudeOpt.WorkerLease.DelegationID() != "del-claude" {
		t.Fatalf("claude options WorkerLease = %#v, want del-claude", claudeOpt.WorkerLease)
	}
	if claudeOpt.ToolPolicy == nil || !claudeOpt.ToolPolicy.Allows("Read") ||
		claudeOpt.ToolPolicy.Allows("Write") || claudeOpt.ToolPolicy.Allows("Bash") || claudeOpt.ToolPolicy.Allows("Task") {
		t.Fatalf("claude read-only ToolPolicy = %#v", claudeOpt.ToolPolicy)
	}
	if claudeOpt.ToolPolicy.BuiltinTools == nil || *claudeOpt.ToolPolicy.BuiltinTools != "Read,Grep,Glob" {
		t.Fatalf("claude BuiltinTools = %v, want Read,Grep,Glob", claudeOpt.ToolPolicy.BuiltinTools)
	}
	oldLease := claudeOpt.WorkerLease
	if err := oldLease.AuthorizeWrite(ctx, f.workspace+"/x.txt", "Write"); !errors.Is(err, agenttypes.ErrWorkerReadOnly) {
		t.Fatalf("claude lease read-only write = %v, want ErrWorkerReadOnly", err)
	}

	codexIn := agenttypes.OpenSessionInput{
		SessionKey:     "codex-ro",
		AgentName:      "codex",
		RootPath:       f.workspace,
		WorkerBoundary: ptrWorkerBoundary(f.boundary("del-codex", agenttypes.WorkerDutyReadOnly)),
	}
	if _, err := p.GetOrCreate(ctx, codexIn); err != nil {
		t.Fatalf("codex read-only admission failed: %v", err)
	}
	mu.Lock()
	codexOpt := codexOptions[len(codexOptions)-1]
	mu.Unlock()
	if codexOpt.WorkerLease == nil || codexOpt.WorkerLease.DelegationID() != "del-codex" {
		t.Fatalf("codex options WorkerLease = %#v, want del-codex", codexOpt.WorkerLease)
	}

	for _, name := range []string{"dsh", "antigravity"} {
		mu.Lock()
		beforeACP := acpCalls
		mu.Unlock()
		_, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{
			SessionKey:     name + "-ro",
			AgentName:      name,
			RootPath:       f.workspace,
			WorkerBoundary: ptrWorkerBoundary(f.boundary("del-"+name, agenttypes.WorkerDutyReadOnly)),
		})
		if !errors.Is(err, agenttypes.ErrWorkerBoundaryUnsupported) {
			t.Fatalf("%s read-only admission error = %v, want ErrWorkerBoundaryUnsupported", name, err)
		}
		mu.Lock()
		afterACP := acpCalls
		mu.Unlock()
		if afterACP != beforeACP {
			t.Fatalf("%s opened ACP process despite unsupported boundary", name)
		}
		if _, ok := p.sessions[name+"-ro"]; ok {
			t.Fatalf("%s left a session entry after rejected admission", name)
		}
	}

	for _, name := range []string{"claude", "codex", "dsh", "antigravity"} {
		_, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{
			SessionKey:     name + "-write",
			AgentName:      name,
			RootPath:       f.workspace,
			WorkerBoundary: ptrWorkerBoundary(f.boundary("del-"+name+"-write", agenttypes.WorkerDutyWrite)),
		})
		if !errors.Is(err, agenttypes.ErrWorkerBoundaryUnsupported) {
			t.Fatalf("%s write admission error = %v, want ErrWorkerBoundaryUnsupported", name, err)
		}
		if _, ok := p.sessions[name+"-write"]; ok {
			t.Fatalf("%s left a session entry after rejected write admission", name)
		}
	}

	_, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey:     "claude-conflict",
		AgentName:      "claude",
		RootPath:       f.workspace,
		ToolPolicy:     &agenttypes.ToolPolicy{AllowedTools: []string{"Read"}, DenyByDefault: true},
		WorkerBoundary: ptrWorkerBoundary(f.boundary("del-claude-conflict", agenttypes.WorkerDutyReadOnly)),
	})
	if !errors.Is(err, agenttypes.ErrWorkerBoundaryUnsupported) {
		t.Fatalf("boundary with explicit tool policy error = %v, want ErrWorkerBoundaryUnsupported", err)
	}

	mu.Lock()
	claudeBefore := len(claudeOptions)
	codexBefore := len(codexOptions)
	acpBefore := acpCalls
	mu.Unlock()
	if _, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{SessionKey: "claude-plain", AgentName: "claude", RootPath: f.workspace}); err != nil {
		t.Fatalf("unmanaged claude session failed: %v", err)
	}
	if _, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{SessionKey: "codex-plain", AgentName: "codex", RootPath: f.workspace}); err != nil {
		t.Fatalf("unmanaged codex session failed: %v", err)
	}
	if _, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{SessionKey: "dsh-plain", AgentName: "dsh", RootPath: f.workspace}); err != nil {
		t.Fatalf("unmanaged acp session failed: %v", err)
	}
	mu.Lock()
	if len(claudeOptions) != claudeBefore+1 || len(codexOptions) != codexBefore+1 || acpCalls != acpBefore+1 {
		t.Fatalf("unmanaged openers calls = claude %d->%d codex %d->%d acp %d->%d",
			claudeBefore, len(claudeOptions), codexBefore, len(codexOptions), acpBefore, acpCalls)
	}
	plainClaude := claudeOptions[len(claudeOptions)-1]
	plainCodex := codexOptions[len(codexOptions)-1]
	mu.Unlock()
	if plainClaude.WorkerLease != nil || plainClaude.ToolPolicy != nil {
		t.Fatalf("unmanaged claude options changed: lease=%v policy=%v", plainClaude.WorkerLease, plainClaude.ToolPolicy)
	}
	if plainCodex.WorkerLease != nil {
		t.Fatalf("unmanaged codex options changed: lease=%v", plainCodex.WorkerLease)
	}

	if _, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey:     "claude-plain",
		AgentName:      "claude",
		RootPath:       f.workspace,
		WorkerBoundary: ptrWorkerBoundary(f.boundary("del-after-plain", agenttypes.WorkerDutyReadOnly)),
	}); !errors.Is(err, agenttypes.ErrWorkerBoundaryInvalid) {
		t.Fatalf("managed request reusing unmanaged session = %v, want ErrWorkerBoundaryInvalid", err)
	}

	mu.Lock()
	oldSession := fakeSessions["claude-ro"]
	mu.Unlock()
	if _, err := p.RevokeWorker("del-claude", "worker-1"); err != nil {
		t.Fatalf("pool revoke worker: %v", err)
	}
	if oldSession.closeCount() != 1 {
		t.Fatalf("old worker session closes = %d, want 1", oldSession.closeCount())
	}
	if err := oldLease.AuthorizeTool("Read"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("old lease after pool revoke = %v, want ErrWorkerBoundaryRevoked", err)
	}
	mu.Lock()
	claudeAfterRevoke := len(claudeOptions)
	mu.Unlock()
	if _, err := p.GetOrCreate(ctx, claudeIn); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("reopen revoked delegation = %v, want ErrWorkerBoundaryRevoked", err)
	}
	mu.Lock()
	if len(claudeOptions) != claudeAfterRevoke {
		t.Fatalf("revoked delegation reopened adapter: options %d -> %d", claudeAfterRevoke, len(claudeOptions))
	}
	mu.Unlock()
	if _, err := p.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey:     "claude-ro-2",
		AgentName:      "claude",
		RootPath:       f.workspace,
		WorkerBoundary: ptrWorkerBoundary(f.boundary("del-claude-2", agenttypes.WorkerDutyReadOnly)),
	}); err != nil {
		t.Fatalf("new delegation after revoke rejected: %v", err)
	}
}

func ptrWorkerBoundary(boundary agenttypes.WorkerBoundary) *agenttypes.WorkerBoundary {
	return &boundary
}

func TestLCWorkerBoundaryReuseChecksScope(t *testing.T) {
	f := newWorkerBoundaryFixture(t)
	p := newWorkerBoundaryTestPool(t, Definition{Name: "claude", Protocol: ProtocolClaudeSDK})
	p.openClaudeSession = func(context.Context, claude.OpenOptions) (agenttypes.Session, error) {
		return &workerBoundaryFakeSession{}, nil
	}
	ctx := context.Background()
	spec := f.boundary("reuse", agenttypes.WorkerDutyReadOnly)
	in := agenttypes.OpenSessionInput{SessionKey: "reuse", AgentName: "claude", RootPath: f.workspace, WorkerBoundary: &spec}
	first, err := p.GetOrCreate(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*agenttypes.OpenSessionInput){
		func(i *agenttypes.OpenSessionInput) { i.WorkerBoundary.Actor = "other" },
		func(i *agenttypes.OpenSessionInput) { i.WorkerBoundary.WorkspaceRoot = t.TempDir() },
		func(i *agenttypes.OpenSessionInput) { i.WorkerBoundary.Duty = agenttypes.WorkerDutyWrite },
		func(i *agenttypes.OpenSessionInput) { i.RootPath = t.TempDir() },
		func(i *agenttypes.OpenSessionInput) { i.AgentName = "codex" },
		func(i *agenttypes.OpenSessionInput) { i.ToolPolicy = &agenttypes.ToolPolicy{} },
	} {
		next, b := in, spec
		next.WorkerBoundary = &b
		change(&next)
		if got, err := p.GetOrCreate(ctx, next); got != nil || err == nil {
			t.Errorf("changed boundary returned session=%v err=%v", got != nil, err)
		}
	}
	if got, err := p.GetOrCreate(ctx, in); err != nil || got != first {
		t.Fatalf("valid reuse failed: %v", err)
	}
}
