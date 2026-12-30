package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/processguard"
	"mindfs/server/internal/agent/proxy"
	agenttypes "mindfs/server/internal/agent/types"
)

// Pool routes agent session creation to protocol-specific runtimes.
type Pool struct {
	cfg                Config
	processCtx         context.Context
	cancel             context.CancelFunc
	mu                 sync.Mutex
	sessions           map[string]*sessionEntry
	runtimeEnv         map[string]map[string]string
	managedEnv         map[string]string
	closed             bool
	acp                *acp.Runtime
	claude             *claude.Runtime
	codex              *codex.Runtime
	workerGate         *agenttypes.WorkerGate
	openClaudeSession  func(context.Context, claude.OpenOptions) (agenttypes.Session, error)
	openCodexSession   func(context.Context, codex.OpenOptions) (agenttypes.Session, error)
	openACPSession     func(context.Context, acp.OpenOptions) (agenttypes.Session, error)
	runtimeLocksMu     sync.Mutex
	runtimeLocks       map[runtimeGroup]*runtimeLock
	memoryMu           sync.RWMutex
	memoryCollectMu    sync.Mutex
	memorySnapshot     MemorySnapshot
	compactProxy       *proxy.Server // nil if startup failed (non-fatal)
	processGuard       processGuard
	pendingProxyTokens map[string]string // sessionKey → proxy token, cleared on session creation
	// antigravityProxyBindings binds one proxy token to the single shared `agy
	// acp` process per configured agent. The process reads its gateway URL once
	// at start, so every later session of the same agent reuses that token
	// rather than registering one the process can never deliver. Folding is
	// attributed per conversation, not per token. Guarded by mu.
	antigravityProxyBindings map[string]string
	agyHookDir               string
	quotaMu                  sync.Mutex
	antigravityQuota         map[string]antigravityQuotaCacheEntry
}

// antigravityProxyBinding names the process token and the session that created
// it. Only that session may fold through it without sharing state.
type antigravityProxyBinding struct {
	token string
	owner string
}

type sessionEntry struct {
	agentName         string
	sessionKey        string
	protocol          Protocol
	session           agenttypes.Session
	lastUsedAt        time.Time
	activeUses        int
	closing           bool
	closeDone         chan struct{}
	proxyToken        string // set when session routes through compactProxy
	compactRestricted bool
	threadID          string // set for Codex sessions routed through compactProxy
	// conversationID is the ACP session id for an Antigravity session. The
	// gateway repeats it in every request body, which is how a shared `agy acp`
	// process's traffic is attributed to the right conversation.
	conversationID string
	codexRouter    bool
	workerLease    *agenttypes.WorkerLease
	channel        string
}

// PoolOptions carries node-local feature configuration that is not part of the
// agents.json definitions.
type PoolOptions struct {
	LiveCompactMode             string
	LiveCompactKeepRounds       int
	LiveCompactKeepTailTokens   int
	LiveCompactMinBlockTokens   int
	LiveCompactMinBodyBytes     int
	LiveCompactMaxDriftMessages int
	LiveCompactRailTokens       int
	LiveCompactMinFoldBytes     int
	LiveCompactMaxFoldBytes     int
	LiveCompactLargeBlockTokens int
	LiveCompactDisableFile      string
	// LiveCompactArchiveDir is where folded tool output is archived. Empty
	// leaves archiving off, which also means mode=on can only observe: every
	// pointer would name a file that does not exist.
	LiveCompactArchiveDir string
	// PrefixGuard is tri-state (nil = on), see proxy.LiveCompactConfig.
	LiveCompactPrefixGuard        *bool
	LiveCompactPrefixUnsafeModels []string
	// ColdFold is tri-state (nil = on), see proxy.LiveCompactConfig.
	LiveCompactColdFold               *bool
	LiveCompactColdRailTokens         int
	LiveCompactCacheTTLSeconds        int
	LiveCompactNetSavingsTokens       int
	LiveCompactBatchInterval          int
	LiveCompactWindowTokens           int
	LiveCompactFirstForward           *bool
	LiveCompactFirstForwardMinBytes   int
	LiveCompactFirstForwardMinSavings int
	// LiveCompactHarnesses 按 harness 覆盖节点策略（`live_compact.harness.*`）。
	LiveCompactHarnesses map[string]fold.HarnessOverride
}

// NewPool creates a new agent pool with default options.
func NewPool(cfg Config) *Pool {
	return NewPoolWithOptions(cfg, PoolOptions{})
}

// NewPoolWithOptions creates a new agent pool with node-local options.
func NewPoolWithOptions(cfg Config, opts PoolOptions) *Pool {
	processCtx, cancel := context.WithCancel(context.Background())
	p := &Pool{
		cfg:                      cfg,
		processCtx:               processCtx,
		cancel:                   cancel,
		sessions:                 make(map[string]*sessionEntry),
		runtimeEnv:               make(map[string]map[string]string),
		pendingProxyTokens:       make(map[string]string),
		antigravityProxyBindings: make(map[string]string),
		acp:                      acp.NewRuntime(processCtx),
		claude:                   claude.NewRuntime(),
		codex:                    codex.NewRuntime(),
		runtimeLocks:             make(map[runtimeGroup]*runtimeLock),
		processGuard:             processguard.New(),
	}
	if ps, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{
		Mode:             opts.LiveCompactMode,
		KeepRounds:       opts.LiveCompactKeepRounds,
		KeepTailTokens:   opts.LiveCompactKeepTailTokens,
		MinBlockTokens:   opts.LiveCompactMinBlockTokens,
		MinBodyBytes:     opts.LiveCompactMinBodyBytes,
		MaxDriftMessages: opts.LiveCompactMaxDriftMessages,
		RailTokens:       opts.LiveCompactRailTokens,
		MinFoldBytes:     opts.LiveCompactMinFoldBytes,
		MaxFoldBytes:     opts.LiveCompactMaxFoldBytes,
		LargeBlockTokens: opts.LiveCompactLargeBlockTokens,
		DisableFile:      opts.LiveCompactDisableFile,
		ArchiveDir:       opts.LiveCompactArchiveDir,
		ArchiveEnabled:   opts.LiveCompactArchiveDir != "",

		PrefixGuard:            opts.LiveCompactPrefixGuard,
		PrefixUnsafeModels:     opts.LiveCompactPrefixUnsafeModels,
		ColdFold:               opts.LiveCompactColdFold,
		ColdRailTokens:         opts.LiveCompactColdRailTokens,
		CacheTTLSeconds:        opts.LiveCompactCacheTTLSeconds,
		NetSavingsTokens:       opts.LiveCompactNetSavingsTokens,
		BatchInterval:          opts.LiveCompactBatchInterval,
		WindowTokens:           opts.LiveCompactWindowTokens,
		FirstForward:           opts.LiveCompactFirstForward,
		FirstForwardMinBytes:   opts.LiveCompactFirstForwardMinBytes,
		FirstForwardMinSavings: opts.LiveCompactFirstForwardMinSavings,
		Harnesses:              opts.LiveCompactHarnesses,
	}); err == nil {
		p.compactProxy = ps
		log.Printf("[agent/pool] compact-strip proxy listening on 127.0.0.1:%d live_compact=%s", ps.Port(), ps.LiveCompactMode())
	} else {
		log.Printf("[agent/pool] compact-strip proxy failed to start (non-fatal): %v", err)
	}
	return p
}

// SupportsDeveloperInstructions reports whether the configured transport can
// carry MindFS instructions outside the user-message history.
func (p *Pool) SupportsDeveloperInstructions(agentName string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	def, ok := p.cfg.GetAgent(strings.TrimSpace(agentName))
	if !ok {
		return false
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	return protocol == ProtocolCodexSDK || protocol == ProtocolClaudeSDK
}

// GetOrCreate returns an existing session handle or creates a new one.
func (p *Pool) GetOrCreate(ctx context.Context, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
	if in.SessionKey == "" {
		return nil, errors.New("session key required")
	}

	if err := prepareWorkerBoundary(&in); err != nil {
		return nil, err
	}
	p.mu.Lock()
retryExisting:
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("agent pool closed")
	}
	if entry, ok := p.sessions[in.SessionKey]; ok {
		if entry.closing {
			done := entry.closeDone
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
			}
			p.mu.Lock()
			goto retryExisting
		}
		if err := checkWorkerSessionReuse(entry, in); err != nil {
			p.mu.Unlock()
			return nil, err
		}
		entry.lastUsedAt = time.Now()
		p.mu.Unlock()
		return entry.session, nil
	}
	def, ok := p.cfg.GetAgent(in.AgentName)
	if !ok {
		p.mu.Unlock()
		return nil, errors.New("agent not configured: " + in.AgentName)
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(in.AgentName)
	}
	p.mu.Unlock()
	unlockRuntime, err := p.lockRuntimeGroupsContext(ctx, []runtimeGroup{{agentName: in.AgentName, protocol: protocol}})
	if err != nil {
		return nil, err
	}
	defer unlockRuntime()

	// A concurrent opener may have created the session while this goroutine
	// waited for the shared runtime lock.
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("agent pool closed")
	}
	if entry, ok := p.sessions[in.SessionKey]; ok && entry != nil && entry.session != nil {
		if err := checkWorkerSessionReuse(entry, in); err != nil {
			p.mu.Unlock()
			return nil, err
		}
		entry.lastUsedAt = time.Now()
		existing := entry.session
		p.mu.Unlock()
		return existing, nil
	}
	p.mu.Unlock()

	lease, err := p.admitWorkerSessionLease(protocol, in)
	if err != nil {
		return nil, err
	}
	// openSession starts subprocesses and can be slow, so keep it outside the pool lock.
	entry := &sessionEntry{sessionKey: in.SessionKey, compactRestricted: !compactMayRead(in) || lease != nil || (in.Probe && protocol == ProtocolACP && strings.EqualFold(strings.TrimSpace(in.AgentName), "antigravity"))}
	bound := false
	if protocol == ProtocolACP && strings.EqualFold(strings.TrimSpace(in.AgentName), "antigravity") {
		defer func() {
			if !bound {
				p.cleanupFailedAGY(in.AgentName, in.SessionKey, in.SessionChannel != "")
			}
		}()
	}
	sess, err := p.openBoundSession(ctx, protocol, def, in, lease, entry)
	if err != nil {

		releaseWorkerLease(lease)
		return nil, err
	}
	if lease != nil {
		if err := lease.CheckActive(); err != nil {
			_ = sess.Close()
			releaseWorkerLease(lease)
			return nil, err
		}
	}
	// Claude and Codex children inherit a process-local proxy URL. If MindFS
	// is hard-killed, they must not survive pointing at that dead port.
	// ACP already starts its own process tree and is intentionally excluded.
	if protocol == ProtocolClaudeSDK || protocol == ProtocolCodexSDK {
		if err := attachSessionProcessID(p.processGuard, sess); err != nil {
			_ = sess.Close()
			releaseWorkerLease(lease)
			return nil, fmt.Errorf("bind agent process to lifetime guard: %w", err)
		}
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = sess.Close()
		releaseWorkerLease(lease)
		return nil, errors.New("agent pool closed")
	}
	// Another goroutine may have created the same session while the lock was released.
	if entry, ok := p.sessions[in.SessionKey]; ok {
		existing := entry.session
		reuseErr := checkWorkerSessionReuse(entry, in)
		entry.lastUsedAt = time.Now()
		p.mu.Unlock()
		if reuseErr != nil || protocol == ProtocolClaudeSDK || lease != nil || in.SessionChannel != "" {
			_ = sess.Close()
		}
		releaseWorkerLease(lease)
		if reuseErr != nil {
			return nil, reuseErr
		}
		return existing, nil
	}
	if lease != nil {
		if err := lease.CheckActive(); err != nil {
			p.mu.Unlock()
			_ = sess.Close()
			releaseWorkerLease(lease)
			return nil, err
		}
	}
	// Codex names its conversation by a thread id; registering it is what lets
	// the proxy attribute (and fold) requests that arrive on /c/{provider}/.
	// Registration happens after the entry is kept, so a session that lost the
	// create race never leaves a mapping behind.
	threadID := ""
	conversationID := ""
	proxyToken := p.pendingProxyTokens[in.SessionKey]
	if protocol == ProtocolCodexSDK && p.compactProxy != nil {
		threadID = strings.TrimSpace(sess.SessionID())
	}
	// Antigravity repeats the ACP session id in every gateway request body as
	// the conversation id. The process is shared, so this mapping — not the
	// token — is what tells the proxy whose traffic this is.
	if protocol == ProtocolACP && p.compactProxy != nil && proxyToken != "" &&
		strings.EqualFold(strings.TrimSpace(in.AgentName), "antigravity") {
		conversationID = strings.TrimSpace(sess.SessionID())
	}
	*entry = sessionEntry{
		compactRestricted: entry.compactRestricted,
		agentName:         in.AgentName,
		sessionKey:        in.SessionKey,
		protocol:          protocol,
		session:           sess,
		lastUsedAt:        time.Now(),
		proxyToken:        proxyToken,

		conversationID: conversationID,
		codexRouter:    protocol == ProtocolCodexSDK && in.ToolPolicy != nil,
		workerLease:    lease,
		channel:        in.SessionChannel,
	}
	p.sessions[in.SessionKey] = entry
	delete(p.pendingProxyTokens, in.SessionKey)
	bound = true
	// Register under the pool lock: a close that took the entry just before
	// this point has already called UnregisterConversation, and registering
	// afterwards would leave a mapping nobody owns. With the entry still in
	// the map, a later close necessarily unregisters what this line creates.
	if conversationID != "" {
		p.syncCompactLocked(entry, nil)
	}
	if threadID != "" {
		p.bindThreadLocked(entry, threadID, codexThreadRethreaded(in.AgentSessionID, threadID))
	}
	p.mu.Unlock()
	p.attachWindowObserver(entry)
	return sess, nil
}

// codexThreadRethreaded reports whether opening a Codex session replaced the
// persisted thread id. An explicit user fork arrives with an empty persisted id
// and never reaches this check, so a true result means the provider-mismatch
// fork ran.
func codexThreadRethreaded(persisted, current string) bool {
	persisted = strings.TrimSpace(persisted)
	current = strings.TrimSpace(current)
	return persisted != "" && current != "" && persisted != current
}
