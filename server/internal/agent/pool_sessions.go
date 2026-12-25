package agent

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

// BeginSessionUse prevents idle cleanup while a turn is using the session.
// The returned function must be called when that use finishes.
func (p *Pool) BeginSessionUse(sessionKey string) func() {
	p.mu.Lock()
	entry := p.sessions[sessionKey]
	if entry == nil || entry.closing {
		p.mu.Unlock()
		return func() {}
	}
	entry.activeUses++
	entry.lastUsedAt = time.Now()
	p.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			if current := p.sessions[sessionKey]; current == entry {
				if current.activeUses > 0 {
					current.activeUses--
				}
				current.lastUsedAt = time.Now()
			}
			p.mu.Unlock()
		})
	}
}

// SupportsSteer reports whether the session for sessionKey has an active
// adapter that declares real steer capability. Absent sessions, closing
// sessions, and all existing adapters default to false (FIFO only).
func (p *Pool) SupportsSteer(sessionKey string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	entry := p.sessions[sessionKey]
	p.mu.Unlock()
	if entry == nil || entry.closing || entry.session == nil {
		return false
	}
	cap, ok := agenttypes.SteerOf(entry.session)
	return ok && cap.SupportsSteer()
}

// SteerCapabilityFor returns the SteerCapability of the given session, if
// the adapter implements one. Callers must check SupportsSteer first:
// a returned capability that reports SupportsSteer()==false must not be used.
func (p *Pool) SteerCapabilityFor(sessionKey string) (agenttypes.SteerCapability, bool) {
	if p == nil {
		return nil, false
	}
	p.mu.Lock()
	entry := p.sessions[sessionKey]
	p.mu.Unlock()
	if entry == nil || entry.closing || entry.session == nil {
		return nil, false
	}
	return agenttypes.SteerOf(entry.session)
}

// Steer injects msg into the active turn of sessionKey when the adapter
// declares steer support. It returns SteerReceiptRejected when the adapter
// does not support steer (callers should queue FIFO instead). A successful
// return of SteerReceiptConfirmed is the only outcome callers may report as
// confirmed; SteerReceiptUnknown must not be replayed. Ordinary SendMessage
// queuing semantics are unchanged.
func (p *Pool) Steer(ctx context.Context, sessionKey, msg string) (agenttypes.SteerReceipt, error) {
	cap, ok := p.SteerCapabilityFor(sessionKey)
	if !ok || !cap.SupportsSteer() {
		return agenttypes.SteerReceiptRejected, nil
	}
	return cap.Steer(ctx, sessionKey, msg)
}

// HasActiveUse 报告这个会话当前有没有回合在跑。session_send / 命令 shell / 子代理流
// 都用 BeginSessionUse 把自己圈起来，所以 activeUses > 0 就是「正在回复」。
//
// 换目录（repoint）第一件事是 pool.Close 掐掉 agent 进程：跑着的回合会被腰斩在半句上、
// 转录停在中间。调用方必须先用这一句问过。开着但空闲的会话不算 —— 那种 Close 是无害的。
func (p *Pool) HasActiveUse(sessionKey string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.sessions[sessionKey]
	return entry != nil && entry.activeUses > 0
}

// HasAnyActiveUse 报告**这台机器上**现在有没有任意会话在跑回合。
//
// 与 HasActiveUse 同一个判据（BeginSessionUse 圈起来的 activeUses>0），只是不挑会话。
// 用途是「这件事会不会腰斩用户正在看的回复」——重装二进制（静默自动更新）要问它：
// 重启会把在途回合连同 agent 进程一起带走，转录停在半句上。
//
// 注意它**不数**排队中的请求与没开始跑的会话：那些还没有 activeUses。
func (p *Pool) HasAnyActiveUse() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, entry := range p.sessions {
		if entry != nil && entry.activeUses > 0 {
			return true
		}
	}
	return false
}

// Close closes a session (not the underlying runtime pool).
func (p *Pool) Close(sessionKey string) {
	p.mu.Lock()
	groups := make([]runtimeGroup, 0, 1)
	if entry := p.sessions[sessionKey]; entry != nil {
		groups = append(groups, runtimeGroup{agentName: entry.agentName, protocol: entry.protocol})
	}
	p.mu.Unlock()
	unlockRuntimes := p.lockRuntimeGroups(groups)
	defer unlockRuntimes()
	entries := p.takeSessions(func(entry *sessionEntry) bool {
		return entry.sessionKey == sessionKey
	})
	if len(entries) == 0 {
		return
	}
	p.closeSessions(entries)
}

func (p *Pool) takeSessions(match func(*sessionEntry) bool) []*sessionEntry {
	p.mu.Lock()
	defer p.mu.Unlock()

	var entries []*sessionEntry
	for key, entry := range p.sessions {
		if entry == nil || !match(entry) {
			continue
		}
		entries = append(entries, entry)
		delete(p.sessions, key)
	}
	return entries
}

// RegisterThread records the thread id the adapter finally learned and makes
// the proxy fold that thread as this session's traffic. Called once per thread
// from the codex event loop; a resumed session registers at open instead. The
// entry is only updated while it still belongs to this thread's session, so a
// late callback from a closed session cannot resurrect its mapping.
func (p *Pool) RegisterThread(sessionKey, threadID string) {
	sessionKey = strings.TrimSpace(sessionKey)
	threadID = strings.TrimSpace(threadID)
	if sessionKey == "" || threadID == "" || p.compactProxy == nil {
		return
	}
	p.mu.Lock()
	entry := p.sessions[sessionKey]
	if entry == nil || entry.closing {
		p.mu.Unlock()
		return
	}
	entry.threadID = threadID
	p.mu.Unlock()
	p.compactProxy.RegisterThread(threadID, sessionKey)
}

func (p *Pool) closeSessions(entries []*sessionEntry) {
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		if entry.session != nil {
			_ = entry.session.Close()
		}
		if entry.conversationID != "" && p.compactProxy != nil {
			// The conversation goes away; the shared process token may stay.
			p.compactProxy.UnregisterConversation(entry.proxyToken, entry.conversationID)
		}
		if entry.proxyToken != "" && p.compactProxy != nil &&
			!p.proxyTokenShared(entry.proxyToken, entry.sessionKey) &&
			!p.proxyTokenBoundToLiveProcess(entry.agentName, entry.proxyToken) {
			p.compactProxy.UnregisterSession(entry.proxyToken)
		}
		if entry.threadID != "" && p.compactProxy != nil {
			p.compactProxy.UnregisterThread(entry.threadID)
		}
		releaseWorkerLease(entry.workerLease)
	}
}

// proxyTokenShared reports whether another live session still routes through
// this token. Antigravity's shared `agy acp` process hands the same token to
// every session of that agent; unregistering it when one of them closes would
// turn the process's next request into an unknown-token 502.
func (p *Pool) proxyTokenShared(token, exceptSessionKey string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, entry := range p.sessions {
		if key == exceptSessionKey || entry == nil {
			continue
		}
		if entry.proxyToken == token {
			return true
		}
	}
	return false
}

// proxyTokenBoundToLiveProcess reports whether this token still belongs to a
// live shared ACP process. Such a process outlives its sessions and keeps using
// its start-time gateway URL, so the token must stay registered until the
// process is gone.
func (p *Pool) proxyTokenBoundToLiveProcess(agentName, token string) bool {
	p.mu.Lock()
	binding := p.antigravityProxyBindings[agentName]
	p.mu.Unlock()
	return binding == token && p.antigravityProcessRunning(agentName)
}

// CloseAll closes all runtime resources.
func (p *Pool) CloseAll() {
	p.mu.Lock()
	p.closed = true
	cancel := p.cancel
	p.cancel = nil
	groups := make([]runtimeGroup, 0, len(p.cfg.Agents))
	for _, def := range p.cfg.Agents {
		protocol := def.Protocol
		if protocol == "" {
			protocol = DefaultProtocol(def.Name)
		}
		groups = append(groups, runtimeGroup{agentName: def.Name, protocol: protocol})
	}
	p.mu.Unlock()

	// Cancel the process lifecycle before waiting for runtime locks. An ACP
	// process may still be initializing while holding one of those locks; its
	// command and initialize RPC both use this context.
	if cancel != nil {
		cancel()
	}

	unlockRuntimes := p.lockRuntimeGroups(groups)
	defer unlockRuntimes()

	p.mu.Lock()
	sessions := p.sessions
	p.sessions = make(map[string]*sessionEntry)
	acpRuntime := p.acp
	claudeRuntime := p.claude
	codexRuntime := p.codex
	p.mu.Unlock()

	// Claude and channel-backed Codex sessions own independent processes rather than a shared
	// runtime, so each resident session must be closed explicitly. Close them
	// concurrently so shutdown is bounded by one SDK grace period.
	var dedicatedCloseWG sync.WaitGroup
	for _, entry := range sessions {
		if entry == nil || (entry.protocol != ProtocolClaudeSDK && entry.channel == "") || entry.session == nil {
			continue
		}
		dedicatedCloseWG.Add(1)
		go func(entry *sessionEntry) {
			defer dedicatedCloseWG.Done()
			if err := entry.session.Close(); err != nil {
				log.Printf("[agent/pool] close_all.dedicated_error session=%s agent=%s err=%v", entry.sessionKey, entry.agentName, err)
			}
		}(entry)
	}
	dedicatedCloseWG.Wait()

	if acpRuntime != nil {
		acpRuntime.CloseAll()
	}
	if claudeRuntime != nil {
		claudeRuntime.CloseAll()
	}
	if codexRuntime != nil {
		codexRuntime.CloseAll()
	}
	for _, entry := range sessions {
		if entry != nil {
			releaseWorkerLease(entry.workerLease)
		}
	}
	guard := p.processGuard
	p.processGuard = nil
	if guard != nil {
		if err := guard.Close(); err != nil {
			log.Printf("[agent/pool] process guard close: %v", err)
		}
	}
}
