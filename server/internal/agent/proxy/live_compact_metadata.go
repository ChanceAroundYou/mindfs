package proxy

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"mindfs/server/internal/agent/fold"
)

const (
	liveCompactMetadataDirName  = "diagnostics"
	liveCompactMetadataFileName = "metadata.jsonl"
	// One node-wide observer bounds memory and disk even when many sessions are
	// busy. It is independent from the folded-turn ledger and chip.
	liveCompactMetadataQueueDepth = 256
	liveCompactMetadataMaxRows    = 10000
	liveCompactMetadataMaxBytes   = 8 << 20
)

const (
	liveCompactEvidenceObserved  = "observed"
	liveCompactEvidenceSimulated = "simulated"
	liveCompactEvidenceReplay    = "exact_replay"
	liveCompactRouteMessages     = "messages"
	liveCompactRouteResponses    = "responses"
	liveCompactRouteChat         = "chat_completions"
)

// liveCompactMetadataRecord is one bounded, content-free observation of a main
// request. It covers requests that were never rewritten and keeps the decision
// inputs needed for offline policy comparison separate from the chip ledger.
type liveCompactMetadataRecord struct {
	SchemaVersion       int                        `json:"schema_version"`
	Evidence            string                     `json:"evidence"`
	TS                  int64                      `json:"ts"`
	SessionBucket       string                     `json:"session_bucket"`
	RequestSequence     uint64                     `json:"request_sequence"`
	ObserverDropped     uint64                     `json:"observer_dropped"`
	MainRequest         bool                       `json:"main_request"`
	Route               string                     `json:"route"`
	Harness             string                     `json:"harness"`
	Completed           bool                       `json:"completed"`
	HTTPStatus          int                        `json:"http_status,omitempty"`
	WindowTokens        int                        `json:"window_tokens"`
	WindowSource        string                     `json:"window_source"`
	Generation          uint64                     `json:"generation"`
	CompactionEpoch     int                        `json:"compaction_epoch"`
	CompactionCount     int                        `json:"compaction_count"`
	CompactionBoundary  string                     `json:"compaction_boundary"`
	EstimatedTokens     int                        `json:"estimated_tokens"`
	ForwardTokens       int                        `json:"forward_tokens"`
	ActualContextTokens int                        `json:"actual_context_tokens"`
	TokenSource         string                     `json:"token_source"`
	EstimateSource      string                     `json:"estimate_source"`
	Plan                fold.PlanStats             `json:"plan"`
	ProtectedBytes      int                        `json:"protected_bytes"`
	CandidateBytes      int                        `json:"candidate_bytes"`
	Candidates          int                        `json:"candidates"`
	GateDecision        string                     `json:"gate_decision"`
	PolicyReason        string                     `json:"policy_reason"`
	DelayReason         string                     `json:"delay_reason"`
	CacheStateBefore    string                     `json:"cache_state_before"`
	CacheStateAfter     string                     `json:"cache_state_after"`
	Cold                bool                       `json:"cold"`
	ColdReason          string                     `json:"cold_reason"`
	Usage               fold.Usage                 `json:"usage"`
	Cost                metadataCost               `json:"cost"`
	Folds               metadataFolds              `json:"folds"`
	ReadBacks           fold.FirstForwardReadStats `json:"read_backs"`
}

type metadataCost struct {
	NewNetTokens              int    `json:"new_net_tokens"`
	StickyNetTokens           int    `json:"sticky_net_tokens"`
	PendingNetTokens          int    `json:"pending_net_tokens"`
	SelectionStrategy         string `json:"selection_strategy"`
	SelectionEvaluations      int    `json:"selection_evaluations"`
	EstimatedRebuildTokens    int    `json:"estimated_rebuild_tokens"`
	EstimatedRebuildSource    string `json:"estimated_rebuild_source"`
	EstimatedNetBenefitTokens int    `json:"estimated_net_benefit_tokens"`
	RewriteTokens             int    `json:"rewrite_tokens"`
	RewriteSource             string `json:"rewrite_source"`
}

type metadataFolds struct {
	Changed            bool `json:"changed"`
	FoldApplied        bool `json:"fold_applied"`
	FoldedBlocks       int  `json:"folded_blocks"`
	NewBlocks          int  `json:"new_blocks"`
	StickyBlocks       int  `json:"sticky_blocks"`
	FirstForwardNew    int  `json:"first_forward_new"`
	FirstForwardReused int  `json:"first_forward_reused"`
	Skipped            int  `json:"skipped"`
	ArchiveFailures    int  `json:"archive_failures"`
}

type liveCompactMetadataObserver struct {
	queue          chan liveCompactMetadataRecord
	dir            string
	maxRows        int
	rows           int
	initialRecords int
	total          atomic.Uint64
	dropped        atomic.Uint64
	stop           chan struct{}
	done           chan struct{}
	closeOnce      sync.Once
}

func newLiveCompactMetadataObserver(dir string, queueDepth, maxRows int) *liveCompactMetadataObserver {
	if queueDepth <= 0 {
		queueDepth = liveCompactMetadataQueueDepth
	}
	if maxRows <= 0 {
		maxRows = liveCompactMetadataMaxRows
	}
	observer := &liveCompactMetadataObserver{
		queue: make(chan liveCompactMetadataRecord, queueDepth),
		dir:   dir, maxRows: maxRows, stop: make(chan struct{}), done: make(chan struct{}),
	}
	observer.initialRecords = 1
	go observer.run()
	return observer
}

func (o *liveCompactMetadataObserver) enqueue(record liveCompactMetadataRecord) bool {
	if o == nil {
		return false
	}
	select {
	case <-o.stop:
		o.dropped.Add(1)
		return false
	default:
	}
	select {
	case o.queue <- record:
		o.total.Add(1)
		return true
	default:
		o.dropped.Add(1)
		return false
	}
}

func (o *liveCompactMetadataObserver) issueSequence() uint64 {
	if o == nil {
		return 0
	}
	return o.total.Add(1)
}

func (o *liveCompactMetadataObserver) droppedCount() uint64 {
	if o == nil {
		return 0
	}
	return o.dropped.Load()
}

func (o *liveCompactMetadataObserver) close() {
	if o == nil {
		return
	}
	o.closeOnce.Do(func() { close(o.stop) })
	<-o.done
}

func (o *liveCompactMetadataObserver) run() {
	defer close(o.done)
	for {
		select {
		case <-o.stop:
			for {
				select {
				case record := <-o.queue:
					o.write(record)
				default:
					return
				}
			}
		case record := <-o.queue:
			o.write(record)
		}
	}
}

func (o *liveCompactMetadataObserver) write(record liveCompactMetadataRecord) {
	if o.dir == "" {
		return
	}
	dir := metadataDirForArchive(o.dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	_ = os.Chmod(dir, 0o700)
	path := filepath.Join(dir, liveCompactMetadataFileName)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	line, err := json.Marshal(record)
	if err == nil {
		_, err = file.Write(append(line, '\n'))
	}
	info, _ := file.Stat()
	_ = file.Close()
	if err != nil {
		return
	}
	o.rows++
	if o.rows > o.maxRows || (info != nil && info.Size() > liveCompactMetadataMaxBytes) {
		o.compact(path)
	}
}

func (o *liveCompactMetadataObserver) compact(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	lines := make([][]byte, 0, o.maxRows)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		lines = append(lines, line)
		if len(lines) > o.maxRows {
			lines = lines[len(lines)-o.maxRows:]
		}
	}
	_ = file.Close()
	temp, err := os.CreateTemp(filepath.Dir(path), ".metadata-*")
	if err != nil {
		return
	}
	tempName := temp.Name()
	for _, line := range lines {
		if _, err = temp.Write(append(line, '\n')); err != nil {
			_ = temp.Close()
			_ = os.Remove(tempName)
			return
		}
	}
	_ = os.Chmod(tempName, 0o600)
	if closeErr := temp.Close(); closeErr != nil {
		_ = os.Remove(tempName)
		return
	}
	if err := os.Rename(tempName, path); err == nil {
		o.rows = len(lines)
	}
}

func metadataDirForArchive(archiveDir string) string {
	return filepath.Clean(archiveDir) + "-" + liveCompactMetadataDirName
}

type liveCompactMetadataRequest struct {
	base liveCompactMetadataRecord
}

type metadataRequestContext struct {
	generation    uint64
	epoch         int
	compactions   int
	boundary      string
	cacheState    string
	sessionBucket string
}

func (s *Server) startMetadataRequest(token, route, harness string, ctx metadataRequestContext, gate liveCompactGate, result foldResult) *liveCompactMetadataRequest {
	if s == nil || s.metadata == nil || ctx.sessionBucket == "" {
		return nil
	}
	window, source := gate.window, gate.windowSource
	if window == 0 {
		resolved := s.foldEngineFor(harness).ResolveWindow(fold.Request{}, "")
		window, source = resolved.Tokens, resolved.Source
	}
	if source == "" {
		source = fold.WindowSourceUnknown
	}
	forward := gate.forwardTokens
	if forward == 0 && gate.est > 0 && result.foldedTokens > 0 {
		forward = gate.est - result.foldedTokens
	}
	if forward <= 0 {
		forward = gate.est
	}
	record := liveCompactMetadataRecord{
		SchemaVersion: 1, Evidence: liveCompactEvidenceObserved, TS: time.Now().Unix(),
		SessionBucket: metadataSessionBucket(ctx.sessionBucket), RequestSequence: s.metadata.issueSequence(),
		MainRequest: true, Route: route, Harness: harness,
		WindowTokens: window, WindowSource: source,
		Generation: ctx.generation, CompactionEpoch: ctx.epoch, CompactionCount: ctx.compactions,
		CompactionBoundary: ctx.boundary, EstimatedTokens: gate.est, ForwardTokens: forward,
		ActualContextTokens: -1, TokenSource: "usage_pending", EstimateSource: "byte_estimator",
		Plan: gate.plan, ProtectedBytes: gate.plan.ProtectedBytes,
		CandidateBytes: gate.plan.CandidateBytes, Candidates: gate.candidates,
		GateDecision: gate.decision, PolicyReason: gate.policyReason, DelayReason: gate.delayReason,
		CacheStateBefore: ctx.cacheState, CacheStateAfter: ctx.cacheState,
		Cold: gate.cold, ColdReason: gate.coldReason,
		Cost: metadataCost{
			NewNetTokens: gate.newNetTokens, StickyNetTokens: gate.stickyNetTokens,
			PendingNetTokens: gate.pendingNetTokens, SelectionStrategy: gate.selectionStrategy,
			SelectionEvaluations:      gate.selectionEvaluations,
			EstimatedRebuildTokens:    gate.estimatedRebuildTokens,
			EstimatedRebuildSource:    gate.estimatedRebuildSource,
			EstimatedNetBenefitTokens: gate.estimatedNetBenefitTokens,
			RewriteTokens:             -1, RewriteSource: "usage_missing",
		},
		Folds: metadataFolds{
			Changed: result.changed(), FoldApplied: result.foldedBlocks > 0,
			NewBlocks: result.newBlocks, StickyBlocks: result.stickyBlocks,
			FirstForwardNew:    result.firstForwardBlocks(),
			FirstForwardReused: result.firstForwardReused(),
			Skipped:            result.skipped, ArchiveFailures: result.archiveFailures,
		},
	}
	return &liveCompactMetadataRequest{base: record}
}

func metadataSessionBucket(identity string) string {
	if identity == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("%x", digest[:8])
}

func (s *Server) metadataRequestContext(token string) (metadataRequestContext, bool) {
	s.mu.Lock()
	st, ok := s.sessions[token]
	if !ok {
		s.mu.Unlock()
		return metadataRequestContext{}, false
	}
	harness := st.harness
	s.mu.Unlock()
	rt := s.harnessRuntimeForMetadata(harness)
	if rt == nil || !rt.cfg.Observes() {
		return metadataRequestContext{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok = s.sessions[token]
	if !ok {
		return metadataRequestContext{}, false
	}
	boundary := "steady"
	if st.live.pendingColdFold {
		boundary = "post_compact"
	} else if st.live.compactionEpoch > 0 {
		boundary = "after_compaction"
	}
	return metadataRequestContext{
		generation: st.generation, epoch: st.live.compactionEpoch,
		compactions: st.compactions, boundary: boundary,
		cacheState:    st.live.cacheEvidence(),
		sessionBucket: token,
	}, true
}

func (s *Server) harnessRuntimeForMetadata(harness string) *harnessRuntime {
	s.harnessMu.Lock()
	defer s.harnessMu.Unlock()
	if rt, ok := s.harnessRuntimes[harness]; ok {
		return rt
	}
	return nil
}

func metadataContextFor(s *Server, token string) metadataRequestContext {
	ctx, _ := s.metadataRequestContext(token)
	return ctx
}

func (s *Server) cacheStateFromSnapshot(token string, fallback string) string {
	if s == nil {
		return fallback
	}
	return s.cacheState(token)
}

func (s *Server) cacheState(token string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.sessions[token]; ok {
		return st.live.cacheEvidence()
	}
	return fold.CacheUnobserved
}

func (r *liveCompactMetadataRequest) complete(status int, usage fold.Usage, after string) {
	if r == nil {
		return
	}
	r.base.HTTPStatus = status
	r.base.Completed = true
	r.base.Usage = usage
	r.base.CacheStateAfter = after
	r.base.ActualContextTokens = -1
	if usage.Source == fold.UsageSourceResponse {
		r.base.ActualContextTokens = usage.ContextTokens
		r.base.TokenSource = "response_usage"
		if usage.RewriteTokens >= 0 {
			r.base.Cost.RewriteTokens = usage.RewriteTokens
			r.base.Cost.RewriteSource = "response_usage"
		}
	} else if usage.MissingReason != "" {
		r.base.TokenSource = "missing:" + usage.MissingReason
	} else {
		r.base.TokenSource = "usage_missing"
	}
}

func (r *liveCompactMetadataRequest) emit(s *Server, token string) {
	if s == nil || s.metadata == nil || r == nil {
		return
	}
	r.base.ReadBacks = s.firstForwardReadStats(token)
	r.base.ObserverDropped = s.metadata.droppedCount()
	s.metadata.enqueue(r.base)
}
