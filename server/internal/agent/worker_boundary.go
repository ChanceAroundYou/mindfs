package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	agenttypes "mindfs/server/internal/agent/types"
)

// workerBoundarySupport states which adapter duties have a mandatory,
// verified boundary. Prompt text and optional harness flags do not qualify.
func workerBoundarySupport(protocol Protocol, agentName string, spec agenttypes.WorkerBoundary) error {
	switch spec.Duty {
	case agenttypes.WorkerDutyReadOnly:
		switch protocol {
		case ProtocolClaudeSDK, ProtocolCodexSDK:
			return nil
		case ProtocolACP:
			return fmt.Errorf("%w: ACP adapter %q has no verified mandatory read-only boundary", agenttypes.ErrWorkerBoundaryUnsupported, strings.TrimSpace(agentName))
		default:
			return fmt.Errorf("%w: protocol %s has no verified worker boundary", agenttypes.ErrWorkerBoundaryUnsupported, protocol)
		}
	case agenttypes.WorkerDutyWrite:
		return fmt.Errorf("%w: write duty is not admitted until workspace isolation, approval and revocation are verified", agenttypes.ErrWorkerBoundaryUnsupported)
	default:
		return fmt.Errorf("%w: unknown duty %q", agenttypes.ErrWorkerBoundaryInvalid, spec.Duty)
	}
}

// Resolve paths outside the pool lock for both new sessions and cache hits.
func prepareWorkerBoundary(in *agenttypes.OpenSessionInput) error {
	if in.WorkerBoundary == nil {
		return nil
	}
	if len(in.Tools) > 0 || in.ToolPolicy != nil {
		return fmt.Errorf("%w: managed worker boundary cannot be combined with explicit tools or tool policy", agenttypes.ErrWorkerBoundaryUnsupported)
	}
	spec, err := in.WorkerBoundary.Canonical()
	if err != nil {
		return err
	}
	if root := strings.TrimSpace(in.RootPath); root != "" {
		resolved, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil || resolved != spec.WorkspaceRoot {
			return fmt.Errorf("%w: session root does not match worker workspace", agenttypes.ErrWorkerBoundaryInvalid)
		}
	}
	in.RootPath = spec.WorkspaceRoot
	in.WorkerBoundary = &spec
	return nil
}

func (p *Pool) admitWorkerSessionLease(protocol Protocol, in agenttypes.OpenSessionInput) (*agenttypes.WorkerLease, error) {
	if in.WorkerBoundary == nil {
		return nil, nil
	}
	spec := *in.WorkerBoundary
	if err := workerBoundarySupport(protocol, in.AgentName, spec); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.workerGate == nil {
		p.workerGate = agenttypes.NewWorkerGate()
	}
	gate := p.workerGate
	p.mu.Unlock()
	return gate.Admit(spec, "pool:"+strings.TrimSpace(in.AgentName))
}

func checkWorkerSessionReuse(entry *sessionEntry, in agenttypes.OpenSessionInput) error {
	boundary := in.WorkerBoundary
	if entry == nil {
		return fmt.Errorf("%w: missing session entry", agenttypes.ErrWorkerBoundaryInvalid)
	}
	if boundary == nil {
		if entry.workerLease != nil {
			return fmt.Errorf("%w: managed session %s requires its worker boundary", agenttypes.ErrWorkerBoundaryInvalid, entry.sessionKey)
		}
		return nil
	}
	if entry.agentName != in.AgentName || !entry.workerLease.MatchesBoundary(*boundary) {
		return fmt.Errorf("%w: session %s belongs to a different worker boundary", agenttypes.ErrWorkerBoundaryInvalid, entry.sessionKey)
	}
	return entry.workerLease.CheckActive()
}

// RevokeWorker revokes a managed delegation and closes every live session that
// holds its lease. Isolation is reported only after closures release writers.
func (p *Pool) RevokeWorker(delegationID, actor string) (agenttypes.WorkerRevocation, error) {
	if p == nil {
		return agenttypes.WorkerRevocation{}, fmt.Errorf("%w: nil pool", agenttypes.ErrWorkerBoundaryInvalid)
	}
	id := strings.TrimSpace(delegationID)
	p.mu.Lock()
	gate := p.workerGate
	p.mu.Unlock()
	if gate == nil {
		return agenttypes.WorkerRevocation{}, fmt.Errorf("%w: delegation %s not found", agenttypes.ErrWorkerBoundaryInvalid, id)
	}
	if _, err := gate.Revoke(id, actor); err != nil {
		return agenttypes.WorkerRevocation{}, err
	}
	p.mu.Lock()
	groups := make([]runtimeGroup, 0, 1)
	for _, entry := range p.sessions {
		if entry == nil || entry.workerLease == nil || entry.workerLease.DelegationID() != id {
			continue
		}
		groups = append(groups, runtimeGroup{agentName: entry.agentName, protocol: entry.protocol})
	}
	p.mu.Unlock()
	unlock := p.lockRuntimeGroups(groups)
	entries := p.takeSessions(func(entry *sessionEntry) bool {
		return entry != nil && entry.workerLease != nil && entry.workerLease.DelegationID() == id
	})
	p.closeSessions(entries)
	unlock()
	return gate.Status(id)
}

func (p *Pool) openClaudeAdapter(ctx context.Context, opts claude.OpenOptions) (agenttypes.Session, error) {
	if p.openClaudeSession != nil {
		return p.openClaudeSession(ctx, opts)
	}
	if p.claude == nil {
		return nil, errors.New("claude runtime unavailable")
	}
	return p.claude.OpenSession(ctx, opts)
}

func (p *Pool) openCodexAdapter(ctx context.Context, opts codex.OpenOptions) (agenttypes.Session, error) {
	if p.openCodexSession != nil {
		return p.openCodexSession(ctx, opts)
	}
	if p.codex == nil {
		return nil, errors.New("codex runtime unavailable")
	}
	return p.codex.OpenSession(ctx, opts)
}

func (p *Pool) openACPAdapter(ctx context.Context, opts acp.OpenOptions) (agenttypes.Session, error) {
	if p.openACPSession != nil {
		return p.openACPSession(ctx, opts)
	}
	if p.acp == nil {
		return nil, errors.New("acp runtime unavailable")
	}
	return p.acp.OpenSession(ctx, opts)
}

func releaseWorkerLease(lease *agenttypes.WorkerLease) {
	if lease != nil {
		lease.Release()
	}
}

// SetClaudeOpenerForTest overrides the Claude session opener for tests.
func (p *Pool) SetClaudeOpenerForTest(fn func(context.Context, claude.OpenOptions) (agenttypes.Session, error)) {
	p.openClaudeSession = fn
}

// WorkerLeaseForTest exposes the worker lease for a live session key.
func (p *Pool) WorkerLeaseForTest(sessionKey string) (*agenttypes.WorkerLease, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.sessions[sessionKey]
	if entry == nil || entry.workerLease == nil {
		return nil, false
	}
	return entry.workerLease, true
}
