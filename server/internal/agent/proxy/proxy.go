// Package proxy provides a lightweight per-session HTTP proxy that trims
// post-compaction attachment bloat (restored skill bodies and plan content)
// from Claude Code requests.
//
// Flow:
//
//	mindfs opens CC session
//	  → injects ANTHROPIC_BASE_URL=http://127.0.0.1:{port}/p/{token}
//	  → injects MINDFS_COMPACT_SIGNAL_URL=http://127.0.0.1:{port}/compact-signal
//	  → injects MINDFS_PROXY_TOKEN={token}
//
//	PostCompact hook fires (only in mindfs-managed sessions)
//	  → POST /compact-signal  body: {"token":"<token>"}
//	  → proxy records the signal (observability only; see below)
//
//	CLI sends requests to /p/{token}/v1/messages
//	  → proxy trims restored skill bodies / plan content when the post-compact
//	    markers are present, forwards to the real ANTHROPIC_BASE_URL
//
//	All other requests: transparent pass-through, no buffering.
//
// Stripping is marker-driven and idempotent rather than gated on the signal:
// the restored attachments stay in the conversation history until the next
// compaction, so they are re-sent on every turn and must be trimmed every time.
// The signal is still accepted (the hook is installed globally) and logged, but
// it does not decide whether to strip.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mindfs/server/internal/agent/fold"
)

// Server is the proxy server. One instance is shared across all Claude sessions
// managed by a single Pool.
type Server struct {
	mu          sync.Mutex
	sessions    map[string]*sessionState // keyed by token
	listener    net.Listener
	srv         *http.Server
	lifecycle   httpLifecycle
	liveCompact LiveCompactConfig
	// archive stores folded tool output. Nil when archiving is disabled, which
	// also disables folding (mode=on still observes).
	archive *archiveStore
	// pointerCache memoizes rendered fold pointers by block content so a
	// resent history costs a hash and a stat per already-folded block instead
	// of a decode, a render, and an archive write. Nil-safe.
	pointerCache *pointerCache
	// ledger is the per-session fold ledger behind the context chip. Nil when
	// no directory is configured.
	ledger *fold.LedgerStore
	// harnessRuntimes holds one runtime per agent harness: its config (node
	// values with the harness override applied), its archive and ledger, and
	// its engine. Guarded by harnessMu; built on first use.
	harnessMu       sync.Mutex
	harnessRuntimes map[string]*harnessRuntime

	// providers maps a provider name to the real upstream behind /c/{name}/...
	// (see provider_route.go). Kept apart from sessions because it is written
	// once at session open, not per request.
	providerMu sync.Mutex
	providers  map[string]providerTarget
	// unknownThreads remembers Codex threads nobody registered, so the log says
	// so once instead of on every turn. Guarded by mu.
	unknownThreads map[string]struct{}
	// unknownConversations does the same for Antigravity conversation ids that
	// arrive before the pool registers them. Guarded by mu.
	unknownConversations map[string]struct{}
	// providerSwitched remembers Codex threads whose history crossed a model
	// provider switch. Their old `reasoning.encrypted_content` was produced by
	// the previous provider and cannot be decrypted by the new one, so the
	// request path drops those items (see provider_switch.go). One marker file
	// per thread under providerSwitchDir keeps the decision across restarts.
	// Guarded by mu.
	providerSwitched  map[string]struct{}
	providerSwitchDir string

	// Emergency brake: the presence of DisableFile turns live-compact off for
	// the running process. Checked at most once per second.
	disableMu        sync.Mutex
	disableCheckedAt time.Time
	disableCache     bool

	// Observation queue. Parsing a multi-megabyte body costs hundreds of
	// milliseconds, so it must never run on the request path. See
	// live_compact_worker.go.
	workMu       sync.Mutex
	workQueues   map[string][]liveCompactJob
	workReady    chan string
	workStop     chan struct{}
	workClosed   bool
	workInFlight int
	workRetained int
	workDropped  int
	workerWG     sync.WaitGroup
}

var sessionGeneration atomic.Uint64

func nextSessionGeneration() uint64 { return sessionGeneration.Add(1) }

func newSessionState(harness, realBaseURL, sessionKey string, foldAllowed bool) *sessionState {
	return &sessionState{
		generation:  nextSessionGeneration(),
		harness:     harness,
		realBaseURL: realBaseURL,
		sessionKey:  sessionKey,
		foldAllowed: foldAllowed,
		live:        liveCompactState{cacheUnknown: true},
	}
}

type sessionState struct {
	// foldMu serialises folding decisions, batch-state mutation and commit
	// bookkeeping for this session only. It is never held across an upstream
	// request and never shared with another session.
	foldMu sync.Mutex
	// readMu serialises read-back progress against firstForward initialisation.
	readMu sync.Mutex
	// generation is unique per registered sessionState; a fold snapshot from
	// an older generation must not write back into a replacement record.
	generation uint64
	// harness is the agent runtime this session belongs to. It selects the
	// config override, the archive and the ledger. Empty means the default
	// harness (Claude Code).
	harness     string
	realBaseURL string // e.g. "https://openwrt.xiaokubao.space/llmux/v1"
	compactions int    // PostCompact signals seen (observability only)
	requests    int    // proxied requests (first one is logged as evidence)
	sessionKey  string // MindFS session key, for the live-compact ledger
	foldAllowed bool   // false for isolated-ConfigDir (Router/workflow) sessions
	live        liveCompactState
	// lastEstimate is the previous messages request's pre-fold size estimate,
	// used for the rail projection (design §12.6).
	lastEstimate int
	// lastActual and lastForwardEst are the calibration pair for the rail: the
	// upstream-reported context size of the previous request and the proxy's
	// estimate for the body it forwarded. Together they let the rail compare
	// against real tokens instead of byte estimates (see foldContext.actualScale).
	// Both halves are committed together when the response sample arrives, so
	// they always describe the same request.
	lastActual     int
	lastForwardEst int
	// pendingForwardEst is the estimator size of the request most recently
	// forwarded. It only becomes half of the calibration pair when that same
	// request's usage sample is accepted (see noteActualContext): dropping it
	// there keeps a request that never reports usage from pairing its estimate
	// with an earlier request's actual.
	pendingForwardEst int
	// calibrationReset marks the next accepted sample as a legitimate step
	// change, so the auxiliary-request guard does not reject it. Set by the
	// harness compaction signals: the request that follows a compaction really
	// is a fraction of the previous context.
	calibrationReset bool
	// commits is the set of blocks this session has committed to folding. It is
	// never evicted: losing it would unfold the whole prefix.
	commits *foldCommits
	// firstForward is the Phase 3 per-session compaction record (separate from
	// historical commits) and firstForwardReads its persisted read-back stats.
	firstForward      *fold.FirstForwardState
	firstForwardReads fold.FirstForwardReadStats
}

// NewServer creates and starts the proxy server on a random loopback port.
func NewServer() (*Server, error) {
	return NewServerWithLiveCompact(LiveCompactConfig{})
}

// NewServerWithLiveCompact starts the proxy with the given context-management
// configuration. The configuration is node-local and defaults to off.
func NewServerWithLiveCompact(liveCompact LiveCompactConfig) (*Server, error) {
	cfg := liveCompact.Normalized()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("proxy: listen: %w", err)
	}
	s := &Server{
		sessions:         make(map[string]*sessionState),
		liveCompact:      cfg,
		harnessRuntimes:  make(map[string]*harnessRuntime),
		providerSwitched: make(map[string]struct{}),
		listener:         ln,
		workQueues:       make(map[string][]liveCompactJob),
	}
	if cfg.ArchiveDir != "" {
		s.providerSwitchDir = filepath.Join(cfg.ArchiveDir, providerSwitchDirName)
	}
	if cfg.ArchiveEnabled && cfg.ArchiveDir != "" {
		s.archive = newArchiveStore(cfg.ArchiveDir,
			time.Duration(cfg.RetentionDays)*24*time.Hour, cfg.MaxArchiveBytes)
		s.pointerCache = newPointerCache()
		s.ledger = fold.NewLedgerStore(filepath.Join(cfg.ArchiveDir, fold.LedgerDirName))
	}
	// The default harness runs on the node configuration and the server's own
	// stores; registering it here means no later request opens them twice.
	s.harnessMu.Lock()
	s.harnessRuntimes[harnessClaude] = &harnessRuntime{
		cfg:          cfg,
		archive:      s.archive,
		pointerCache: s.pointerCache,
		ledger:       s.ledger,
		engine:       fold.NewEngine(cfg, adapterForHarness(harnessClaude), s.archive, s.pointerCache),
	}
	s.harnessMu.Unlock()
	s.initLiveCompactWorkers()
	if cfg.Mode == LiveCompactOn && s.archive == nil {
		// mode=on without an archive directory cannot fold: every pointer would
		// name a file that does not exist. Say so rather than silently
		// observing.
		log.Printf("[live-compact] mode=on but no archive directory; observing only")
	}
	if cfg.Observes() && s.liveCompactDisabled() {
		log.Printf("[live-compact] disabled by brake file %s", cfg.DisableFile)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/compact-signal", s.handleCompactSignal)
	mux.HandleFunc("/p/", s.handleProxied)
	mux.HandleFunc("/c/", s.handleProvider)
	s.srv = &http.Server{Handler: s.lifecycle.wrap(mux)}
	go func() {
		if err := s.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("[proxy] serve error: %v", err)
		}
	}()
	return s, nil
}

// Port returns the local port the proxy is listening on.
func (s *Server) Port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

// RegisterSession and its variants live in register.go: session registration
// is also where the harness (and therefore the wire adapter) is chosen.

// Close shuts down the proxy server.
func (s *Server) Close() error {
	err := s.srv.Close()
	s.lifecycle.wait()
	s.closeLiveCompactWorkers()
	return err
}

// handleCompactSignal accepts the PostCompact hook's notification.
// Body: {"token":"<token>"}
//
// Stripping no longer depends on this signal (see the package comment), but the
// hook is installed globally, so the endpoint must stay accepted and must not
// fail the hook when the session is unknown.
func (s *Server) handleCompactSignal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 512)).Decode(&body); err != nil || body.Token == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	st, ok := s.sessions[body.Token]
	s.mu.Unlock()
	if ok {
		// Same lock order as the request fold path: never hold s.mu while
		// waiting on a session's fold lock, then revalidate the mapping under
		// s.mu once the fold lock is held.
		st.foldMu.Lock()
		s.mu.Lock()
		if s.sessions[body.Token] == st {
			st.generation = nextSessionGeneration()
			st.compactions++
			st.live.compactionEpoch++
			// The request that follows a compaction carries the whole transcript
			// again, so the upstream prefix cache is cold for it: the one moment a
			// fold is free (design 2026-11-20 §5). Consumed by the next decision
			// that has something to fold.
			st.live.pendingColdFold = true
			st.live.pendingColdFoldAt = time.Now()
			// A compaction starts a new context generation: pending candidate
			// accumulation and the interval clock must not leak across it, and the
			// old cache/miss observations describe the previous transcript.
			st.live.batch = fold.NewBatchState(st.live.compactionEpoch, false)
			st.live.cacheUnknown = false
			st.live.cacheMissingReason = ""
			st.live.noReadStreak = 0
			st.live.expectCacheRebuild = false
			// The request after a compaction carries a fraction of the previous
			// context; the calibration guard must not read that drop as a small
			// auxiliary request and keep the old scale.
			st.calibrationReset = true
		}
		s.mu.Unlock()
		st.foldMu.Unlock()
	}
	log.Printf("[proxy] post-compact signal token=%s", ShortToken(body.Token))
	w.WriteHeader(http.StatusNoContent)
}

// handleProxied handles all requests from the CLI.
// URL pattern: /p/{token}/v1/...
func (s *Server) handleProxied(w http.ResponseWriter, r *http.Request) {
	// Extract token and remainder path from /p/{token}/...
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/p/"), "/", 2)
	if len(parts) < 2 {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	token := parts[0]
	remainder := "/" + parts[1]

	if s.isContextReadPath(remainder) {
		s.handleProxiedContextRead(w, r, token)
		return
	}

	s.mu.Lock()
	st, ok := s.sessions[token]
	realBaseURL := ""
	harness := harnessClaude
	firstRequest := false
	if ok {
		realBaseURL = st.realBaseURL
		harness = st.harness
		st.requests++
		firstRequest = st.requests == 1
	}
	s.mu.Unlock()

	if !ok {
		http.Error(w, "unknown session token", http.StatusBadGateway)
		return
	}

	if firstRequest {
		// 只在首个请求打一行：这是「CLI 真的走了代理」的线上证据（曾经
		// proxy 因为没有上游地址整条链路静默不生效，日志里一行都没有）。
		log.Printf("[proxy] first request token=%s path=%s", ShortToken(token), remainder)
	}

	// Build target URL.
	target, err := url.Parse(strings.TrimRight(realBaseURL, "/") + remainder)
	if err != nil {
		http.Error(w, "bad upstream url", http.StatusInternalServerError)
		return
	}
	if r.URL.RawQuery != "" {
		target.RawQuery = r.URL.RawQuery
	}

	// Read request body.
	body, oversize, err := readProxyBody(r.Body)
	if err != nil {
		http.Error(w, "read body", http.StatusInternalServerError)
		return
	}
	if oversize {
		log.Printf("[proxy] body-too-large route=messages token=%s limit=%d", ShortToken(token), maxProxyBodyBytes)
		writeBodyTooLarge(w)
		return
	}

	// Trim post-compact attachments. stripCompactPayload short-circuits with a
	// substring check when no marker is present, so ordinary requests pay only
	// one scan of the body.
	if len(body) > 0 {
		if stripped := stripCompactPayload(body); len(stripped) != len(body) {
			// 只记尺寸，不记内容：这是「压缩后剥离真的生效」的唯一线上证据。
			log.Printf("[proxy] compact-strip token=%s before=%d after=%d",
				ShortToken(token), len(body), len(stripped))
			body = stripped
		}
	}

	// Live compact, in two stages.
	//
	// Fold first: in mode=on the body may be rewritten here, and the worker
	// below must observe what is actually forwarded (otherwise the measured
	// candidate set would describe a request that never left the process).
	// foldRequest also measures the original size and applies the rail gate
	// (design §12.6), so it runs for shadow too: that is what lets a shadow node
	// preview the policy it would apply.
	//
	// Then observe off the request path. The load-bearing invariant is that
	// the body slice handed to the worker is never written again: foldRequest
	// returns a new slice, stripCompactPayload before it also returns a new
	// one, and forwarding uses bytes.NewReader. keep-alive of that property is
	// pinned by TestLiveCompactSharesBodyWithoutRacingTheRewrite.
	//
	// Known artifact: in mode=on the worker fingerprints the folded body, so
	// `drift` also counts our own fold boundary — each turn a newly folded
	// round looks like the CLI rewrote that message (observed 3/5/7 on a real
	// session). It is not a bug and nothing reads drift but the log; the drift
	// gate in the design is measured in shadow, where the body is untouched.
	var turn *liveCompactTurn
	var messagesLedger *foldLedgerPending
	var chatLedger *foldLedgerPending
	// chatStateKey is token except for an Antigravity chat request whose
	// conversation the pool registered. One shared `agy acp` process carries
	// several conversations on one token, so its fold state and ledger must be
	// looked up per conversation; an unregistered conversation keeps token and
	// is forwarded unfolded, because attributing it to the token's owner would
	// mix two conversations.
	chatStateKey := token
	chatConversation := false
	if r.Method == http.MethodPost {
		switch {
		case isMessagesPath(remainder):
			// Assign, never declare: `body, _, gate := ...` here would shadow the
			// outer body inside the if-block and forward the unfolded bytes.
			var gate liveCompactGate
			body, _, messagesLedger, gate = s.foldRequestLedger(token, body)
			turn = s.observeLiveCompact(token, body, gate)
			if turn != nil {
				turn.ledger = messagesLedger
			} else if messagesLedger != nil {
				// Below min_body_bytes there is no observation turn; keep the
				// legacy immediate row with an explicit missing-usage marker so
				// small-body disable/observe paths remain synchronous.
				s.writeFoldLedger(token, messagesLedger, usageTotals{})
				messagesLedger = nil
			}
		case harness == harnessAntigravity && isChatCompletionsPath(remainder):
			// Antigravity has no observation worker: the Chat Completions body
			// is folded synchronously and its ledger is written once the response
			// usage is known. `turn` stays nil so the Messages observer never
			// parses a chat body.
			stateKey, conversationID := s.registeredConversationState(token, body)
			if stateKey == "" {
				s.noteUnknownConversation(token, conversationID)
				break
			}
			chatStateKey = stateKey
			chatConversation = true
			body, _, chatLedger, _ = s.foldRequestLedgerFor(chatStateKey, adapterChat, body)
		}
	}

	trackMessages := isMessagesPath(remainder) && (turn != nil || messagesLedger != nil ||
		(s.harnessRuntimeFor(harnessClaude).cfg.Observes() &&
			!s.liveCompactDisabled() && s.sessionFoldAllowed(token)))

	// Forward request.
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		s.finishUsageOnError(token, chatStateKey, turn, messagesLedger, chatLedger, trackMessages)
		http.Error(w, "build request", http.StatusInternalServerError)
		return
	}
	req.Header = r.Header.Clone()
	req.Header.Del("Host")

	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		s.finishUsageOnError(token, chatStateKey, turn, messagesLedger, chatLedger, trackMessages)
		http.Error(w, "upstream error: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// Copy response headers.
	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	// SSE 必须逐块下发：CLI 的流式事件只有几十字节，攒满 net/http 的 4KB
	// 缓冲才发出去会把「逐字输出」变成「一阵一阵」的。
	//
	// usage 扫描只在未压缩响应上启用：带 Content-Encoding 的体是压缩字节，
	// 逐块解压只为观测不值得，宁可把 actual 记成未知。
	var scanner *usageScanner
	reader := io.Reader(resp.Body)
	if (trackMessages || chatConversation || chatLedger != nil) && resp.Header.Get("Content-Encoding") == "" {
		scanner = newUsageScanner()
		reader = io.TeeReader(resp.Body, scanner)
	}
	_, _ = io.Copy(&flushWriter{w: w}, reader)
	s.recordProxyResponseUsage(resp, scanner, token, chatStateKey, turn, messagesLedger, chatLedger, chatConversation, trackMessages)
}

// flushWriter 在每次 Write 之后 flush，保持上游 SSE 的实时性。
// 底层 Writer 不支持 http.Flusher 时退化成普通缓冲，不影响正确性。
type flushWriter struct {
	w io.Writer
}

func (f *flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if flusher, ok := f.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return n, err
}

// ShortToken is the log identity of a fold token. The first eight bytes are
// enough for a Claude session key, but not for the provider route's
// "thread:<uuid>": every Codex request would log as "thread:0". For those the
// prefix is kept and the distinguishing tail is added.
func ShortToken(token string) string {
	const keep = 8
	if len(token) <= keep {
		return token
	}
	if index := strings.LastIndexByte(token, ':'); index >= 0 && len(token)-index-1 > keep {
		return token[:index+1] + token[len(token)-keep:]
	}
	return token[:keep]
}
