package proxy

import (
	"crypto/sha256"
	"fmt"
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
	liveCompactEvidenceReplay    = "metadata_summary"
	liveCompactRouteMessages     = "messages"
	liveCompactRouteResponses    = "responses"
	liveCompactRouteChat         = "chat_completions"
)

// liveCompactMetadataRecord is one bounded, content-free observation of a main
// request. It covers requests that were never rewritten and keeps the decision
// inputs needed for offline policy comparison separate from the chip ledger.
type liveCompactMetadataRecord struct {
	StreamOutcome string `json:"stream_outcome,omitempty"`
	GatewayClass  string `json:"gateway_class,omitempty"`
	Recovery      string `json:"recovery,omitempty"`

	SchemaVersion       int                        `json:"schema_version"`
	Evidence            string                     `json:"evidence"`
	TS                  int64                      `json:"ts"`
	SessionBucket       string                     `json:"session_bucket"`
	SampleSequence      uint64                     `json:"sample_sequence,omitempty"`
	ProcessEpoch        int64                      `json:"process_epoch,omitempty"`
	RequestSequence     uint64                     `json:"request_sequence"`
	ObserverDropped     uint64                     `json:"observer_dropped"`
	MainRequest         bool                       `json:"main_request"`
	Route               string                     `json:"route"`
	Harness             string                     `json:"harness"`
	Interrupted         bool                       `json:"interrupted,omitempty"`
	Completed           bool                       `json:"completed"`
	HTTPStatus          int                        `json:"http_status,omitempty"`
	WindowTokens        int                        `json:"window_tokens"`
	WindowSource        string                     `json:"window_source"`
	Generation          uint64                     `json:"generation"`
	CompactionEpoch     int                        `json:"compaction_epoch"`
	CompactionCount     int                        `json:"compaction_count"`
	CompactionBoundary  string                     `json:"compaction_boundary"`
	EstimatedTokens     int                        `json:"estimated_tokens"`
	ProjectedTokens     int                        `json:"projected_tokens"`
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
	CacheReadPresent    bool                       `json:"cache_read_present"`
	CacheWritePresent   bool                       `json:"cache_write_present"`
	UsageProvenance     string                     `json:"usage_provenance,omitempty"`
	Usage               fold.Usage                 `json:"usage"`
	Cost                metadataCost               `json:"cost"`
	Folds               metadataFolds              `json:"folds"`
	Shadow              *fold.PolicyShadows        `json:"shadow,omitempty"`
	BindingReason       string                     `json:"binding_reason,omitempty"`
	Projection          *metadataProjection        `json:"projection,omitempty"`
	ReadBacks           fold.FirstForwardReadStats `json:"read_backs"`
}

type metadataCost struct {
	SelectionRejections       fold.SelectionRejections `json:"selection_rejections"`
	AttributedRebuildTokens   int                      `json:"attributed_rebuild_tokens"`
	AttributedRebuildSource   string                   `json:"attributed_rebuild_source,omitempty"`
	NewNetTokens              int                      `json:"new_net_tokens"`
	StickyNetTokens           int                      `json:"sticky_net_tokens"`
	PendingNetTokens          int                      `json:"pending_net_tokens"`
	SelectionStrategy         string                   `json:"selection_strategy"`
	SelectionEvaluations      int                      `json:"selection_evaluations"`
	EstimatedRebuildTokens    int                      `json:"estimated_rebuild_tokens"`
	EstimatedRebuildSource    string                   `json:"estimated_rebuild_source"`
	EstimatedNetBenefitTokens int                      `json:"estimated_net_benefit_tokens"`
	RewriteTokens             int                      `json:"rewrite_tokens"`
	RewriteSource             string                   `json:"rewrite_source"`
}

type metadataFolds struct {
	WireSavedBytes         int  `json:"wire_saved_bytes"`
	Changed                bool `json:"changed"`
	FoldApplied            bool `json:"fold_applied"`
	FoldedBlocks           int  `json:"folded_blocks"`
	NewBlocks              int  `json:"new_blocks"`
	StickyBlocks           int  `json:"sticky_blocks"`
	FirstForwardSavedBytes int  `json:"first_forward_saved_bytes"`
	FirstForwardNew        int  `json:"first_forward_new"`
	FirstForwardReused     int  `json:"first_forward_reused"`
	Skipped                int  `json:"skipped"`
	ArchiveFailures        int  `json:"archive_failures"`
}

type liveCompactMetadataObserver struct {
	queue        chan liveCompactMetadataRecord
	dir          string
	maxRows      int
	processEpoch int64
	rows         int
	initialized  bool
	total        atomic.Uint64
	completed    atomic.Uint64
	dropped      atomic.Uint64
	stop         chan struct{}
	done         chan struct{}
	closeOnce    sync.Once
}

func newLiveCompactMetadataObserver(dir string, queueDepth, maxRows int) *liveCompactMetadataObserver {
	if queueDepth <= 0 {
		queueDepth = liveCompactMetadataQueueDepth
	}
	if maxRows <= 0 {
		maxRows = liveCompactMetadataMaxRows
	}
	observer := &liveCompactMetadataObserver{
		queue:        make(chan liveCompactMetadataRecord, queueDepth),
		processEpoch: time.Now().UnixNano(),
		dir:          dir, maxRows: maxRows, stop: make(chan struct{}), done: make(chan struct{}),
	}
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

func metadataDirForArchive(archiveDir string) string {
	return filepath.Clean(archiveDir) + "-" + liveCompactMetadataDirName
}

type liveCompactMetadataRequest struct {
	sample *cacheSampleRequest
	base   liveCompactMetadataRecord
}

type metadataRequestContext struct {
	readBacks     fold.FirstForwardReadStats
	binding       hostBinding
	sample        *cacheSampleRequest
	sequence      uint64
	generation    uint64
	epoch         int
	compactions   int
	boundary      string
	cacheState    string
	sessionBucket string
}

func (s *Server) startMetadataRequest(token, route, harness string, ctx metadataRequestContext, gate liveCompactGate, result foldResult) *liveCompactMetadataRequest {
	if s == nil || s.metadata == nil || ctx.sessionBucket == "" || ctx.sample == nil || ctx.sample.auxiliary {
		return nil
	}
	if ctx.binding.host != "" {
		harness = ctx.binding.host
	}
	window, source := gate.window, gate.windowSource
	if window == 0 {
		engine := s.foldEngineFor(harness)
		if ctx.binding.protocol != "" {
			engine = s.harnessRuntimeFor(ctx.binding.host).engines[ctx.binding.protocol]
		}
		if engine == nil {
			return nil
		}
		resolved := engine.ResolveWindow(fold.Request{}, "")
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
		SessionBucket: metadataSessionBucket(ctx.sessionBucket), RequestSequence: ctx.sequence,
		SampleSequence: ctx.sample.seq, ProcessEpoch: s.metadata.processEpoch,
		MainRequest: true, Route: route, Harness: harness, BindingReason: ctx.binding.reason,
		WindowTokens: window, WindowSource: source,
		Generation: ctx.generation, CompactionEpoch: ctx.epoch, CompactionCount: ctx.compactions,
		CompactionBoundary: ctx.boundary, ProjectedTokens: gate.projected, EstimatedTokens: gate.est, ForwardTokens: forward,
		ActualContextTokens: -1, TokenSource: "usage_pending", EstimateSource: "byte_estimator",
		Plan: gate.plan, ProtectedBytes: gate.plan.ProtectedBytes,
		CandidateBytes: gate.plan.CandidateBytes, Candidates: gate.candidates,
		GateDecision: gate.decision, PolicyReason: gate.policyReason, DelayReason: gate.delayReason,
		CacheStateBefore: ctx.cacheState, CacheStateAfter: ctx.cacheState,
		Cold: gate.cold, ColdReason: gate.coldReason, Shadow: gate.policyShadows,
		Cost: metadataCost{
			NewNetTokens: gate.newNetTokens, StickyNetTokens: gate.stickyNetTokens,
			PendingNetTokens: gate.pendingNetTokens, SelectionStrategy: gate.selectionStrategy,
			SelectionEvaluations:      gate.selectionEvaluations,
			SelectionRejections:       gate.selectionRejections,
			EstimatedRebuildTokens:    gate.estimatedRebuildTokens,
			EstimatedRebuildSource:    gate.estimatedRebuildSource,
			EstimatedNetBenefitTokens: gate.estimatedNetBenefitTokens,
			RewriteTokens:             -1, RewriteSource: "usage_missing",
			AttributedRebuildTokens: -1, AttributedRebuildSource: "usage_missing",
		},
		Folds: metadataFolds{
			Changed: result.changed(), FoldApplied: result.foldedBlocks > 0,
			WireSavedBytes: gate.wireSavedBytes,
			FoldedBlocks:   result.foldedBlocks, NewBlocks: result.newBlocks, StickyBlocks: result.stickyBlocks,
			FirstForwardNew:    result.firstForwardBlocks(),
			FirstForwardReused: result.firstForwardReused(),
			Skipped:            result.skipped, ArchiveFailures: result.archiveFailures,
		},
	}
	record.ReadBacks = ctx.readBacks
	if ctx.sample.probe != nil {
		record.Projection = &ctx.sample.probe.info
	}
	if result.firstForward != nil {
		record.Folds.ArchiveFailures += result.firstForward.ArchiveFailures
		record.Folds.FirstForwardSavedBytes = result.firstForward.CompactedBytes
	}
	return &liveCompactMetadataRequest{base: record, sample: ctx.sample}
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
	if st.live.compactionEpoch > 0 && st.live.pendingColdFold {
		boundary = "post_compact"
	} else if st.live.compactionEpoch > 0 {
		boundary = "after_compaction"
	}
	return metadataRequestContext{
		generation: st.generation, epoch: st.live.compactionEpoch,
		compactions: st.compactions, boundary: boundary,
		cacheState:    st.live.cacheEvidence(),
		sessionBucket: st.sessionKey,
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
	if s.metadata == nil {
		return metadataRequestContext{}
	}
	ctx, _ := s.metadataRequestContext(token)
	return ctx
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
	if usage.MissingReason == "interrupted" {
		r.base.Interrupted = true
	}
	r.base.HTTPStatus = status
	r.base.Completed = true
	r.base.Usage = usage
	r.base.CacheStateAfter = after
	r.base.ActualContextTokens = -1
	r.base.Cost.AttributedRebuildTokens, r.base.Cost.AttributedRebuildSource = metadataAttributedRebuild(r.base.Folds.Changed, usage, r.base.CacheWritePresent)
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

func (r *liveCompactMetadataRequest) finish(s *Server, token string, status int, usage fold.Usage) {
	if r == nil {
		return
	}
	r.complete(status, usage, s.cacheState(token))
	r.emit(s, token)
}

func (r *liveCompactMetadataRequest) emit(s *Server, token string) {
	if s == nil || s.metadata == nil || r == nil {
		return
	}
	s.mu.Lock()
	st := s.sessions[token]
	r.base.CacheStateAfter = fold.CacheUnobserved
	if st != nil && st.generation == r.base.Generation && st.live.compactionEpoch == r.base.CompactionEpoch && r.sample != nil && r.sample.owner == st && st.live.cacheSampleAppliedSeq == r.sample.seq {
		r.base.CacheStateAfter = st.live.cacheEvidence()
	}
	if r.base.Projection != nil {
		snapshot := *r.base.Projection
		if snapshot.Completion == 0 {
			snapshot.Completion = s.metadata.completed.Add(1)
		}
		r.base.Projection = &snapshot
	}
	s.mu.Unlock()
	r.base.ObserverDropped = s.metadata.droppedCount()
	s.metadata.enqueue(r.base)
}
