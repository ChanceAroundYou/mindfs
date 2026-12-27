package proxy

import (
	"hash/maphash"

	"mindfs/server/internal/agent/fold"
)

// Request-time predictions and response-time eligibility. Never persist the
// prefix stamps, route identifiers or the source text used to compare them.
type metadataProjection struct {
	HistoryDetail string `json:"history_detail,omitempty"`
	CapacityMatch string `json:"capacity_match,omitempty"`

	BaseSequence  uint64 `json:"base_sequence,omitempty"`
	Paired        int    `json:"paired,omitempty"`
	Tail          int    `json:"tail,omitempty"`
	Pressure      int    `json:"pressure,omitempty"`
	Reason        string `json:"reason"`
	Acceptance    string `json:"acceptance"`
	FreshEstimate int    `json:"fresh_estimate"`
	RebuildLimit  int    `json:"rebuild_limit"`
	OutputPresent bool   `json:"output_present"`
	Completion    uint64 `json:"completion,omitempty"`
	RouteBucket   uint64 `json:"route_bucket,omitempty"`
}

var routeSeed = maphash.MakeSeed()

type projectionBase struct {
	revision             uint64
	seq, generation      uint64
	epoch, window        int
	raw, forward, actual int
	point                fold.HistoryPoint
}
type projectionProbe struct {
	info        metadataProjection
	base        projectionBase
	trace       fold.HistoryProbe
	raw, window int
	messages    bool
	revision    uint64
}

// Route changes are real context boundaries even when a provider keeps the
// same thread ID. Invalidate observations, never discard persisted pointers.
func (s *Server) startProjection(owner *sessionState, b hostBinding, upstream string, raw int) *projectionProbe {
	route := maphash.String(routeSeed, b.host+"\x00"+b.protocol+"\x00"+upstream)
	s.mu.Lock()
	defer s.mu.Unlock()
	if upstream == "" && owner.routeBucket != 0 {
		route = owner.routeBucket
	}
	change := owner.routeBucket != 0 && owner.routeBucket != route
	if change {
		owner.generation = nextSessionGeneration()
		owner.lastActual, owner.lastForwardEst, owner.pendingForwardEst, owner.lastEstimate = 0, 0, 0, 0
		owner.live.lastContext, owner.live.lastCacheContext, owner.live.lastCacheRead, owner.live.lastCacheCreation = 0, 0, 0, 0
		owner.live.lastCacheFields = 0
		owner.live.expectCacheRebuild = false
		owner.live.batch = nil
		owner.projection = projectionBase{}
		s.markCacheUnobservedLocked(owner, "route_change")
	}
	owner.routeBucket = route
	if s.metadata == nil || owner.sessionKey == "" || b.actions&calibrate == 0 {
		return nil
	}
	base := owner.projection
	p := &projectionProbe{base: base, raw: raw, messages: b.protocol == adapterAnthropic, revision: owner.windowRevision,
		info: metadataProjection{Reason: "no_baseline", RouteBucket: route, FreshEstimate: -1, RebuildLimit: -1, Acceptance: "unobserved"}}
	switch {
	case change:
		p.info.Reason = "route_change"
	case base.seq == 0:
	case base.revision != owner.windowRevision:
		p.info.Reason = "window_change"
	case base.generation != owner.generation || base.epoch != owner.live.compactionEpoch:
		p.info.Reason = "context_reset"
	default:
		p.trace.Base = base.point
		p.info.BaseSequence = base.seq
	}
	return p
}

func (p *projectionProbe) predict(engine *fold.Engine, gate liveCompactGate) {
	b := p.base
	p.window = gate.window
	a := &p.info
	a.HistoryDetail = p.trace.HistoryDetail
	a.Pressure = engine.PressureLine(gate.window)
	switch {
	case !p.trace.Current.Valid():
		a.Reason = "unsupported"
		if gate.decision == gateObserveOnly || gate.decision == gateDisabled || gate.decision == fold.GateScanFailed {
			a.Reason = gate.decision
		}
	case a.BaseSequence == 0:
		return
	case b.window != gate.window:
		a.Reason = "window_change"
	case p.trace.Reason != "ok" && !(p.trace.Reason == "history_changed" && p.trace.CapacityMatch == "whitespace"):
		a.Reason = p.trace.Reason
	case b.forward <= 0 || b.actual <= 0 || b.raw <= 0:
		a.Reason = "invalid_base"
	default:
		n, d := (fold.Estimate{Actual: b.actual, ForwardEst: b.forward}).Scale()
		scaled := func(delta int) int { return int(int64(max(0, delta)) * int64(n) / int64(d)) }
		a.Reason, a.CapacityMatch = p.trace.Reason, p.trace.CapacityMatch
		a.Paired = b.actual + scaled(p.raw-b.raw)
		a.Tail = b.actual + scaled(p.trace.Tail)
		if a.Reason != "ok" {
			return
		}
		a.FreshEstimate = scaled(p.trace.Fresh)
		if p.trace.Affected >= 0 {
			a.RebuildLimit = min(b.actual, scaled(p.trace.Affected))
		}
	}
}

// A missing usage or cancellation leaves the last good capacity pair intact.
// Nothing here feeds cache heat, economics, the live rail or the commit log.
func (req *cacheSampleRequest) acceptProjection(t usageTotals) {
	p := req.probe
	if p == nil {
		return
	}
	a := &p.info
	fields := t.cacheFields()
	switch {
	case p.revision != req.owner.windowRevision:
		a.Acceptance = "window_change"
	case t.MissingReason == "recovery_replaced":
		a.Acceptance = t.MissingReason
	case t.invalid:
		a.Acceptance = "invalid_usage"
	case t.MissingReason == "interrupted":
		a.Acceptance = "interrupted"
	case t.MissingReason == fold.UsageMissingUpstreamUnreachable:
		a.Acceptance = "unreachable"
	case !t.Seen || fields&cacheFieldsContext == 0:
		a.Acceptance = "missing_usage"
	case p.messages && fields != cacheFieldsAll:
		a.Acceptance = "missing_fields"
	case t.ContextTokens() <= 0:
		a.Acceptance = "zero_context"
	case !p.trace.Current.Valid() || req.forwardEst <= 0:
		a.Acceptance = "unsupported"
	default:
		a.Acceptance = "accepted"
		req.owner.projection = projectionBase{revision: p.revision, seq: req.seq, generation: req.generation, epoch: req.epoch, window: p.window, raw: p.raw, forward: req.forwardEst, actual: t.ContextTokens(), point: p.trace.Current}
	}
}

func (r *cacheSampleRequest) rejectProjection(reason string) {
	if r.probe != nil && r.probe.info.Acceptance == "unobserved" {
		r.probe.info.Acceptance = reason
	}
}
