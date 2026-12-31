package types

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Worker execution boundary primitives for managed delegations. A boundary is
// the declared capability (duty, workspace, approval) and a lease is the live
// capability issued when a managed session is admitted. Adapters consult the
// lease at their mandatory execution gates; ordinary unmanaged sessions never
// carry a lease and keep their legacy behavior.
var (
	ErrWorkerBoundaryInvalid     = errors.New("worker boundary invalid")
	ErrWorkerReadOnly            = errors.New("worker boundary read-only")
	ErrWorkerBoundaryRevoked     = errors.New("worker boundary revoked")
	ErrWorkerWorkspaceOutside    = errors.New("worker boundary path outside workspace")
	ErrWorkerWriterConflict      = errors.New("worker boundary writer conflict")
	ErrWorkerBoundaryUnsupported = errors.New("worker boundary unsupported")
	ErrWorkerApprovalDenied      = errors.New("worker boundary approval denied")
)

// WorkerDuty is the responsibility granted to a managed worker delegation.
type WorkerDuty string

const (
	WorkerDutyReadOnly WorkerDuty = "read_only"
	WorkerDutyWrite    WorkerDuty = "write"
)

// WorkerApprovalRequest is the controlled entry point for operations that
// require approval rather than being allowed unconditionally.
type WorkerApprovalRequest struct {
	DelegationID  string
	Actor         string
	Origin        string
	Action        string
	Tool          string
	Path          string
	WorkspaceRoot string
}

type WorkerApprovalDecision string

const (
	WorkerApprovalAllow WorkerApprovalDecision = "allow"
	WorkerApprovalDeny  WorkerApprovalDecision = "deny"
)

// WorkerApprovalFunc decides one approval request. Read-only delegations never
// consult it: approval cannot override a read-only boundary.
type WorkerApprovalFunc func(ctx context.Context, req WorkerApprovalRequest) (WorkerApprovalDecision, error)

// WorkerBoundary declares the managed delegation's duty and workspace.
type WorkerBoundary struct {
	Files           []string              // exact text file names, supplied by trusted delegation only
	ResourceHandler WorkerResourceHandler // trusted, identity-bound resource gateway
	DelegationID    string
	Actor           string
	Duty            WorkerDuty
	WorkspaceRoot   string
	HomeDir         string
	Approval        WorkerApprovalFunc
}

// WorkerRevocation reports the outcome of revoking a delegation. Isolated is
// true only after the boundary is revoked and every active writer lease has
// been released or closed.
type WorkerRevocation struct {
	DelegationID   string
	Actor          string
	Revoked        bool
	RevokedLeases  int
	PendingWriters int
	Isolated       bool
}

// WorkerReadOnlyToolPolicy builds the deny-by-default tool policy for a
// read-only worker session, including the Claude CLI --tools subset.
func WorkerReadOnlyToolPolicy() *ToolPolicy {
	builtins := "Read,Grep,Glob"
	return &ToolPolicy{
		AllowedTools: []string{"Read", "Grep", "Glob"},
		DisallowedTools: []string{
			"Write", "Edit", "MultiEdit", "NotebookEdit", "Bash", "BashOutput",
			"KillShell", "Task", "Agent", "WebFetch", "WebSearch",
			"AskUserQuestion", "TodoWrite",
		},
		DenyByDefault: true,
		BuiltinTools:  &builtins,
	}
}

// IsWorkerReadOnlyTool reports whether a tool name only observes.
func IsWorkerReadOnlyTool(name string) bool {
	switch strings.TrimSpace(name) {
	case "Read", "Grep", "Glob", "Search", "Think":
		return true
	default:
		return false
	}
}

type workerDelegation struct {
	boundary WorkerBoundary
	revoked  bool
	leases   map[*WorkerLease]struct{}
}

// WorkerGate owns delegation state, single-writer tracking, and revocations.
type WorkerGate struct {
	mu          sync.Mutex
	delegations map[string]*workerDelegation
	writers     map[string]*WorkerLease // canonical workspace root -> active writer
}

func NewWorkerGate() *WorkerGate {
	return &WorkerGate{
		delegations: make(map[string]*workerDelegation),
		writers:     make(map[string]*WorkerLease),
	}
}

// WorkerLease is a live capability tied to one delegation. Child leases share
// the same delegation revocation state and are always read-only or narrower.
type WorkerLease struct {
	gate          *WorkerGate
	delegation    *workerDelegation
	delegationID  string
	actor         string
	duty          WorkerDuty
	workspaceRoot string
	origin        string
	writer        bool
	released      bool
}

func validateWorkerBoundary(spec *WorkerBoundary) (WorkerBoundary, error) {
	if spec == nil {
		return WorkerBoundary{}, fmt.Errorf("%w: nil boundary", ErrWorkerBoundaryInvalid)
	}
	out := *spec
	if err := validateWorkerFiles(&out); err != nil {
		return WorkerBoundary{}, err
	}
	out.DelegationID = strings.TrimSpace(out.DelegationID)
	out.Actor = strings.TrimSpace(out.Actor)
	out.WorkspaceRoot = strings.TrimSpace(out.WorkspaceRoot)
	out.HomeDir = strings.TrimSpace(out.HomeDir)
	if out.DelegationID == "" {
		return WorkerBoundary{}, fmt.Errorf("%w: delegation id required", ErrWorkerBoundaryInvalid)
	}
	if out.Actor == "" {
		return WorkerBoundary{}, fmt.Errorf("%w: actor required", ErrWorkerBoundaryInvalid)
	}
	if out.Duty != WorkerDutyReadOnly && out.Duty != WorkerDutyWrite {
		return WorkerBoundary{}, fmt.Errorf("%w: unknown duty %q", ErrWorkerBoundaryInvalid, out.Duty)
	}
	if out.WorkspaceRoot == "" || !filepath.IsAbs(out.WorkspaceRoot) {
		return WorkerBoundary{}, fmt.Errorf("%w: workspace root must be absolute", ErrWorkerBoundaryInvalid)
	}
	root, err := filepath.EvalSymlinks(filepath.Clean(out.WorkspaceRoot))
	if err != nil {
		return WorkerBoundary{}, fmt.Errorf("%w: resolve workspace root: %v", ErrWorkerBoundaryInvalid, err)
	}
	if root == string(filepath.Separator) {
		return WorkerBoundary{}, fmt.Errorf("%w: workspace root cannot be filesystem root", ErrWorkerBoundaryInvalid)
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return WorkerBoundary{}, fmt.Errorf("%w: workspace root is not a directory", ErrWorkerBoundaryInvalid)
	}
	out.WorkspaceRoot = root
	if out.HomeDir != "" {
		if !filepath.IsAbs(out.HomeDir) {
			return WorkerBoundary{}, fmt.Errorf("%w: home dir must be absolute", ErrWorkerBoundaryInvalid)
		}
		out.HomeDir = filepath.Clean(out.HomeDir)
	}
	return out, nil
}

// Canonical resolves the workspace before pool lookup without mutating caller state.
func (b WorkerBoundary) Canonical() (WorkerBoundary, error) {
	return validateWorkerBoundary(&b)
}

// MatchesBoundary compares a canonical request with this lease's immutable scope.
func (l *WorkerLease) MatchesBoundary(b WorkerBoundary) bool {
	return l != nil && l.delegation != nil && l.delegationID == b.DelegationID &&
		l.actor == b.Actor && l.duty == b.Duty && l.workspaceRoot == b.WorkspaceRoot &&
		(l.delegation.boundary.ResourceHandler == nil) == (b.ResourceHandler == nil) &&
		l.delegation.boundary.HomeDir == b.HomeDir && slices.Equal(l.delegation.boundary.Files, b.Files)
}

// Admit creates the single lease for a new delegation. A revoked delegation id
// is permanently closed to re-admission.
func (g *WorkerGate) Admit(spec WorkerBoundary, origin string) (*WorkerLease, error) {
	if g == nil {
		return nil, fmt.Errorf("%w: nil gate", ErrWorkerBoundaryInvalid)
	}
	canonical, err := validateWorkerBoundary(&spec)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.delegations == nil {
		g.delegations = make(map[string]*workerDelegation)
	}
	if g.writers == nil {
		g.writers = make(map[string]*WorkerLease)
	}
	if existing := g.delegations[canonical.DelegationID]; existing != nil {
		if existing.revoked {
			return nil, fmt.Errorf("%w: delegation %s", ErrWorkerBoundaryRevoked, canonical.DelegationID)
		}
		return nil, fmt.Errorf("%w: delegation %s already active", ErrWorkerBoundaryInvalid, canonical.DelegationID)
	}
	writer := canonical.Duty == WorkerDutyWrite
	if writer {
		for active := range g.writers {
			if active == canonical.WorkspaceRoot || strings.HasPrefix(active, canonical.WorkspaceRoot+string(filepath.Separator)) || strings.HasPrefix(canonical.WorkspaceRoot, active+string(filepath.Separator)) {
				return nil, fmt.Errorf("%w: workspace %s has active writer", ErrWorkerWriterConflict, canonical.WorkspaceRoot)
			}
		}
	}
	delegation := &workerDelegation{
		boundary: canonical,
		leases:   make(map[*WorkerLease]struct{}),
	}
	lease := &WorkerLease{
		gate:          g,
		delegation:    delegation,
		delegationID:  canonical.DelegationID,
		actor:         canonical.Actor,
		duty:          canonical.Duty,
		workspaceRoot: canonical.WorkspaceRoot,
		origin:        strings.TrimSpace(origin),
		writer:        writer,
	}
	delegation.leases[lease] = struct{}{}
	g.delegations[canonical.DelegationID] = delegation
	if writer {
		g.writers[canonical.WorkspaceRoot] = lease
	}
	return lease, nil
}

// DeriveChildLease issues a read-only lease for a descendant process. It
// shares the parent's delegation revocation state and never widens capability.
func (g *WorkerGate) DeriveChildLease(parent *WorkerLease, origin string) (*WorkerLease, error) {
	if g == nil || parent == nil || parent.gate != g || parent.delegation == nil {
		return nil, fmt.Errorf("%w: lease not owned by gate", ErrWorkerBoundaryInvalid)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if parent.released || parent.delegation.revoked {
		return nil, fmt.Errorf("%w: delegation %s", ErrWorkerBoundaryRevoked, parent.delegationID)
	}
	child := &WorkerLease{
		gate:          g,
		delegation:    parent.delegation,
		delegationID:  parent.delegationID,
		actor:         parent.actor,
		duty:          WorkerDutyReadOnly,
		workspaceRoot: parent.workspaceRoot,
		origin:        strings.TrimSpace(origin),
	}
	parent.delegation.leases[child] = struct{}{}
	return child, nil
}

func (l *WorkerLease) DelegationID() string { return l.delegationID }
func (l *WorkerLease) Duty() WorkerDuty     { return l.duty }
func (l *WorkerLease) Origin() string       { return l.origin }

// CheckActive reports whether the lease and its delegation are still active.
func (l *WorkerLease) CheckActive() error {
	if l == nil || l.gate == nil {
		return fmt.Errorf("%w: nil lease", ErrWorkerBoundaryInvalid)
	}
	l.gate.mu.Lock()
	defer l.gate.mu.Unlock()
	if l.released || l.delegation == nil || l.delegation.revoked {
		return fmt.Errorf("%w: delegation %s", ErrWorkerBoundaryRevoked, l.delegationID)
	}
	return nil
}

// AuthorizeTool checks a tool call against the lease. Read-only leases allow
// only observing tools; revoked leases deny all tools.
func (l *WorkerLease) AuthorizeTool(tool string) error {
	if l == nil || l.gate == nil {
		return fmt.Errorf("%w: nil lease", ErrWorkerBoundaryInvalid)
	}
	name := strings.TrimSpace(tool)
	l.gate.mu.Lock()
	defer l.gate.mu.Unlock()
	if l.released || l.delegation == nil || l.delegation.revoked {
		return fmt.Errorf("%w: delegation %s", ErrWorkerBoundaryRevoked, l.delegationID)
	}
	if len(l.delegation.boundary.Files) > 0 && name != RouterToolPrefix+"worker_read" && name != RouterToolPrefix+"worker_write" && !(name == RouterToolPrefix+"worker_resource" && l.delegation.boundary.ResourceHandler != nil && l.duty == WorkerDutyWrite) {
		return ErrWorkerBoundaryInvalid
	}
	if l.duty == WorkerDutyReadOnly && !IsWorkerReadOnlyTool(name) {
		return fmt.Errorf("%w: tool %s", ErrWorkerReadOnly, name)
	}
	return nil
}

// AuthorizeWrite checks a write path and any configured approval gateway.
// Read-only leases refuse before consulting approval; revoked leases refuse all.
func (l *WorkerLease) AuthorizeWrite(ctx context.Context, path, tool string) error {
	if l == nil || l.gate == nil {
		return fmt.Errorf("%w: nil lease", ErrWorkerBoundaryInvalid)
	}
	l.gate.mu.Lock()
	if l.released || l.delegation == nil || l.delegation.revoked {
		id := l.delegationID
		l.gate.mu.Unlock()
		return fmt.Errorf("%w: delegation %s", ErrWorkerBoundaryRevoked, id)
	}
	if l.duty == WorkerDutyReadOnly {
		l.gate.mu.Unlock()
		return fmt.Errorf("%w: tool %s", ErrWorkerReadOnly, strings.TrimSpace(tool))
	}
	root := l.workspaceRoot
	approval := l.delegation.boundary.Approval
	request := WorkerApprovalRequest{
		DelegationID:  l.delegationID,
		Actor:         l.actor,
		Origin:        l.origin,
		Action:        "write",
		Tool:          strings.TrimSpace(tool),
		Path:          path,
		WorkspaceRoot: root,
	}
	l.gate.mu.Unlock()

	if _, err := resolveWorkerTarget(root, path); err != nil {
		return err
	}
	if approval != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		decision, err := approval(ctx, request)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWorkerApprovalDenied, err)
		}
		if decision != WorkerApprovalAllow {
			return fmt.Errorf("%w: write %s", ErrWorkerApprovalDenied, path)
		}
	}
	// Revocation may land while approval is blocked; re-check before allowing.
	l.gate.mu.Lock()
	defer l.gate.mu.Unlock()
	if l.released || l.delegation == nil || l.delegation.revoked {
		return fmt.Errorf("%w: delegation %s", ErrWorkerBoundaryRevoked, l.delegationID)
	}
	return nil
}

// Release relinquishes the lease and any active writer slot. It is idempotent.
func (l *WorkerLease) Release() {
	if l == nil || l.gate == nil {
		return
	}
	l.gate.mu.Lock()
	defer l.gate.mu.Unlock()
	if l.released {
		return
	}
	l.released = true
	if l.delegation != nil {
		delete(l.delegation.leases, l)
	}
	if l.writer && l.gate.writers[l.workspaceRoot] == l {
		delete(l.gate.writers, l.workspaceRoot)
	}
}

// Revoke permanently revokes a delegation, denying all of its active leases.
// The actor must match the delegation's actor. Revoking closes the entry point
// immediately; Isolated remains false until active writers release.
func (g *WorkerGate) Revoke(delegationID, actor string) (WorkerRevocation, error) {
	if g == nil {
		return WorkerRevocation{}, fmt.Errorf("%w: nil gate", ErrWorkerBoundaryInvalid)
	}
	id := strings.TrimSpace(delegationID)
	actor = strings.TrimSpace(actor)
	g.mu.Lock()
	defer g.mu.Unlock()
	delegation := g.delegations[id]
	if delegation == nil {
		return WorkerRevocation{}, fmt.Errorf("%w: delegation %s not found", ErrWorkerBoundaryInvalid, id)
	}
	if actor != delegation.boundary.Actor {
		return WorkerRevocation{}, fmt.Errorf("%w: actor mismatch for delegation %s", ErrWorkerBoundaryInvalid, id)
	}
	delegation.revoked = true
	return g.revocationLocked(id), nil
}

// Status reports the current revocation and isolation state for a delegation.
func (g *WorkerGate) Status(delegationID string) (WorkerRevocation, error) {
	if g == nil {
		return WorkerRevocation{}, fmt.Errorf("%w: nil gate", ErrWorkerBoundaryInvalid)
	}
	id := strings.TrimSpace(delegationID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.delegations[id] == nil {
		return WorkerRevocation{}, fmt.Errorf("%w: delegation %s not found", ErrWorkerBoundaryInvalid, id)
	}
	return g.revocationLocked(id), nil
}

func (g *WorkerGate) revocationLocked(id string) WorkerRevocation {
	delegation := g.delegations[id]
	result := WorkerRevocation{
		DelegationID: id,
		Actor:        delegation.boundary.Actor,
		Revoked:      delegation.revoked,
	}
	for lease := range delegation.leases {
		if lease.released {
			continue
		}
		result.RevokedLeases++
		if lease.writer {
			result.PendingWriters++
		}
	}
	result.Isolated = delegation.revoked && result.PendingWriters == 0
	return result
}

func resolveWorkerTarget(workspaceRoot, path string) (string, error) {
	raw := strings.TrimSpace(path)
	if raw == "" {
		return "", fmt.Errorf("%w: empty write path", ErrWorkerBoundaryInvalid)
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(workspaceRoot, raw)
	}
	resolved := resolveExistingWorkerPrefix(filepath.Clean(raw))
	rel, err := filepath.Rel(workspaceRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %s", ErrWorkerWorkspaceOutside, path)
	}
	return resolved, nil
}

func resolveExistingWorkerPrefix(path string) string {
	current := path
	var suffix []string
	for {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
	return filepath.Clean(path)
}
