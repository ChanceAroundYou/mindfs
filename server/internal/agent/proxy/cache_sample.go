package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	"mindfs/server/internal/agent/fold"
)

const (
	cacheStateHot              = fold.CacheHot
	cacheStateUnconfirmedMiss  = fold.CacheUnconfirmedMiss
	cacheStateCold             = fold.CacheCold
	cacheStateUnobserved       = fold.CacheUnobserved
	cacheStateMissingFields    = fold.CacheMissingFields
	cacheStateExpectedMiss     = fold.CacheExpectedMiss
	cacheMissingParseFailed    = "parse_failed"
	cacheMissingFieldsReason   = "missing_fields"
	cacheExpectedRebuildReason = "expected_rebuild"
)

const (
	cacheFieldsNone = 0
	cacheFieldsRead = 1 << iota
	cacheFieldsWrite
	cacheFieldsContext
	cacheFieldsAll = cacheFieldsRead | cacheFieldsWrite | cacheFieldsContext
)

type cacheSampleInput struct {
	seen            bool
	fields          int
	cacheRead       int
	cacheWrite      int
	context         int
	lastContext     int
	noReadStreak    int
	expectedRebuild bool
}

type cacheSampleStatus struct {
	State         string
	ConfirmedCold bool
	Reason        string
}

// classifyCacheSample treats a zero only when the wire actually supplied it.
// One quiet response is a cold start, not proof that caching is disabled.
func classifyCacheSample(in cacheSampleInput) cacheSampleStatus {
	if !in.seen {
		return cacheSampleStatus{State: cacheStateUnobserved, Reason: "not_observed"}
	}
	if in.fields&cacheFieldsRead == 0 {
		return cacheSampleStatus{State: cacheStateMissingFields, Reason: cacheMissingFieldsReason}
	}
	if in.cacheRead > 0 || (in.fields&cacheFieldsWrite != 0 && in.cacheWrite > 0) {
		return cacheSampleStatus{State: cacheStateHot}
	}
	if in.expectedRebuild {
		return cacheSampleStatus{State: cacheStateExpectedMiss, Reason: cacheExpectedRebuildReason}
	}
	if in.fields&cacheFieldsAll != cacheFieldsAll {
		return cacheSampleStatus{State: cacheStateMissingFields, Reason: cacheMissingFieldsReason}
	}
	streak := in.noReadStreak
	if streak < 1 {
		streak = 1
	}
	if streak >= fold.ColdNoReadStreak {
		return cacheSampleStatus{State: cacheStateCold, ConfirmedCold: true, Reason: fold.ColdReasonNoRead}
	}
	return cacheSampleStatus{State: cacheStateUnconfirmedMiss, Reason: "zero_read_once"}
}

// cacheSampleRequest is captured after this request's fold and before it is
// sent. Responses are accepted only while this remains the newest main request
// for the same session record, generation, and compaction epoch.
type cacheSampleRequest struct {
	probe           *projectionProbe
	protocol        string
	economics       foldEconomics
	token           string
	owner           *sessionState
	generation      uint64
	epoch           int
	seq             uint64
	forwardEst      int
	auxiliary       bool
	expectedRebuild bool
	requestTTL      string
}

func (s *Server) bindCacheSampleRequest(token string, owner *sessionState, est int) *cacheSampleRequest {
	return s.bindCacheSampleRequestForOwner(token, owner, est, false, "")
}

func (s *Server) cacheSampleOwner(token string) *sessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[token]
}

func (s *Server) bindBoundRequest(token string, body []byte) *cacheSampleRequest {
	owner := s.cacheSampleOwner(token)
	if owner == nil {
		return nil
	}
	est := estimateByteTokens(body)
	return s.bindCacheSampleRequestForOwner(token, owner, est, false, "")
}

func (s *Server) bindCacheSampleRequestForOwner(token string, owner *sessionState, est int, expectedRebuild bool, requestTTL string) *cacheSampleRequest {
	return s.bindClassifiedSample(token, owner, est, expectedRebuild, requestTTL, nil)
}

// Bind the reported usage to the verified forwarded size, but classify a
// foldable request once, before rewriting. Unplanned requests use their own
// wire size because they had no earlier classification.
func (s *Server) bindClassifiedSample(token string, owner *sessionState, est int, expectedRebuild bool, requestTTL string, preFoldAuxiliary *bool) *cacheSampleRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(token, owner) {
		return nil
	}
	if owner.live.cacheSampleEpoch != owner.live.compactionEpoch {
		owner.live.cacheSampleEpoch = owner.live.compactionEpoch
		owner.live.cacheUnknown = true
		owner.live.cacheMissingReason = "compaction_boundary"
		owner.live.lastCacheState = cacheStateUnobserved
		owner.live.noReadStreak = 0
		owner.live.lastCacheContext = 0
		owner.live.lastCacheRead = 0
		owner.live.lastCacheCreation = 0
		owner.live.lastCacheFields = cacheFieldsNone
		owner.live.lastCacheTTL = ""
		owner.live.lastCacheTTLSource = ""
		owner.live.expectCacheRebuild = false
	}
	auxiliary := owner.auxiliarySampleFor(est)
	if preFoldAuxiliary != nil {
		auxiliary = *preFoldAuxiliary
	}
	expected := owner.live.expectCacheRebuild
	req := &cacheSampleRequest{
		protocol:        adapterAnthropic,
		token:           token,
		owner:           owner,
		generation:      owner.generation,
		epoch:           owner.live.compactionEpoch,
		forwardEst:      est,
		auxiliary:       auxiliary,
		expectedRebuild: expectedRebuild || expected,
		requestTTL:      requestTTL,
	}
	if req.auxiliary {
		return req
	}
	owner.live.nextCacheSampleSeq++
	req.seq = owner.live.nextCacheSampleSeq
	owner.live.lastCacheSampleSeq = req.seq
	return req
}

func (s *Server) commitCacheSample(req *cacheSampleRequest, totals usageTotals) error {
	if req == nil {
		return errors.New("proxy: nil cache sample request")
	}
	if req.auxiliary {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentSessionLocked(req.token, req.owner) {
		req.rejectProjection("stale_owner")
		return errors.New("proxy: stale cache sample generation")
	}
	owner := req.owner
	if req.generation != owner.generation || req.epoch != owner.live.compactionEpoch {
		req.rejectProjection("stale_epoch")
		return errors.New("proxy: stale cache sample epoch")
	}
	if req.seq != owner.live.lastCacheSampleSeq {
		req.rejectProjection("stale_sequence")
		return errors.New("proxy: stale cache sample sequence")
	}
	if req.seq <= owner.live.cacheSampleAppliedSeq {
		return errors.New("proxy: duplicate cache sample response")
	}
	owner.live.cacheSampleAppliedSeq = req.seq
	if req.probe != nil && s.metadata != nil {
		req.probe.info.Completion = s.metadata.completed.Add(1)
	}
	req.acceptProjection(totals)
	if totals.invalid {
		s.markCacheUnobservedLocked(owner, "invalid_usage")
		return nil
	}
	if req.trustworthyContext(totals) && totals.cacheFields()&(cacheFieldsRead|cacheFieldsContext) == (cacheFieldsRead|cacheFieldsContext) {
		owner.live.feedback.observe(req, totals.ContextTokens(), totals.CacheReadInputTokens)
	} else {
		owner.live.feedback = foldFeedback{}
	}
	s.applyCacheSampleLocked(owner, req, totals)
	return nil
}

func (req *cacheSampleRequest) trustworthyContext(t usageTotals) bool {
	fields := t.cacheFields()
	return t.Seen && fields&cacheFieldsContext != 0 && (req.protocol != adapterAnthropic || fields == cacheFieldsAll)
}

func (s *Server) applyCacheSampleLocked(owner *sessionState, req *cacheSampleRequest, totals usageTotals) {
	if !totals.Seen {
		s.markCacheUnobservedLocked(owner, totals.MissingReason)
		return
	}
	fields := totals.cacheFields()
	trustedContext := req.trustworthyContext(totals)
	if (trustedContext && totals.ContextTokens() > 0) || (req.protocol == adapterAnthropic && fields&cacheFieldsRead != 0 && totals.CacheReadInputTokens > 0) {
		owner.live.lastUsageAt = time.Now()
	}
	if req.protocol == adapterAnthropic && !trustedContext {
		owner.live.lastCacheContext = 0
	}
	if trustedContext && totals.ContextTokens() > 0 {
		owner.live.lastCacheContext = totals.ContextTokens()
		owner.live.lastContext = totals.ContextTokens()
		if req.forwardEst > 0 {
			owner.lastActual = totals.ContextTokens()
			owner.lastForwardEst = req.forwardEst
			owner.calibrationReset = false
		}
	}
	owner.live.lastCacheRead, owner.live.lastCacheCreation = 0, 0
	if fields&cacheFieldsRead != 0 {
		owner.live.lastCacheRead = totals.CacheReadInputTokens
	}
	if fields&cacheFieldsWrite != 0 {
		owner.live.lastCacheCreation = totals.CacheCreationInputTokens
	}
	owner.live.cacheSampleEpoch = owner.live.compactionEpoch
	owner.live.lastCacheFields = fields
	if fields&cacheFieldsRead != 0 && fields&cacheFieldsContext != 0 && totals.CacheReadInputTokens > 0 {
		// A positive read is enough to call the cache hot, while the missing
		// write field still prevents zero-write attribution and cold inference.
		owner.live.cacheUnknown = false
	} else if fields == cacheFieldsAll {
		owner.live.cacheUnknown = false
	} else {
		owner.live.cacheUnknown = true
	}
	if owner.live.cacheUnknown {
		owner.live.cacheMissingReason = cacheMissingFieldsReason
	} else {
		owner.live.cacheMissingReason = ""
	}
	owner.live.lastCacheTTL = ""
	owner.live.lastCacheTTLSource = ""
	if totals.CacheTTL != "" {
		owner.live.lastCacheTTL = totals.CacheTTL
		owner.live.lastCacheTTLSource = "response"
	} else if req.requestTTL != "" {
		owner.live.lastCacheTTL = req.requestTTL
		owner.live.lastCacheTTLSource = "request"
	}

	streak := 0
	if fields == cacheFieldsAll && totals.ContextTokens() > 0 {
		streak = owner.live.noReadStreak
		if totals.CacheReadInputTokens == 0 {
			if totals.CacheCreationInputTokens == 0 && !req.expectedRebuild {
				streak++
			} else {
				streak = 0
			}
		} else {
			streak = 0
		}
	}
	owner.live.noReadStreak = streak
	status := classifyCacheSample(cacheSampleInput{
		seen: true, fields: fields,
		cacheRead: totals.CacheReadInputTokens, cacheWrite: totals.CacheCreationInputTokens,
		context: totals.ContextTokens(), lastContext: owner.live.lastContext,
		noReadStreak: streak, expectedRebuild: req.expectedRebuild,
	})
	owner.live.lastCacheState = status.State
	if status.State == cacheStateUnobserved || status.State == cacheStateMissingFields {
		owner.live.cacheUnknown = true
	}
	if fields == cacheFieldsAll || status.State == cacheStateHot || status.State == cacheStateExpectedMiss {
		owner.live.expectCacheRebuild = false
	}
	if owner.live.cacheUnknown {
		owner.live.cacheMissingReason = status.Reason
	} else {
		owner.live.cacheMissingReason = ""
	}
}

func (s *Server) markCacheUnobservedLocked(owner *sessionState, reason string) {
	owner.live.feedback = foldFeedback{}
	owner.live.cacheUnknown = true
	owner.live.noReadStreak = 0
	owner.live.lastCacheState = cacheStateUnobserved
	if reason == "" {
		reason = fold.UsageMissingNoUsageBlock
	}
	owner.live.cacheMissingReason = reason
}

// noteCacheParseFailure records an unreadable usage-bearing response without
// moving any numeric observation. A later valid response can restore a known
// state because the failure is not treated as a zero-token sample.
func (s *Server) noteCacheParseFailure(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if owner := s.sessions[token]; owner != nil {
		s.markCacheUnobservedLocked(owner, cacheMissingParseFailed)
	}
}

func (s *Server) noteCacheMissing(token string, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if owner := s.sessions[token]; owner != nil {
		s.markCacheUnobservedLocked(owner, reason)
	}
}

func (st *sessionState) auxiliarySampleFor(est int) bool {
	if st.calibrationReset || est <= 0 || st.lastForwardEst <= 0 {
		return false
	}
	return est*4 < st.lastForwardEst
}

// HasUsageFields reports whether the response exposed enough fields to make a
// cache conclusion. Legacy manually-built totals have no presence mask and are
// treated as complete; wire scanners always set one.
func (t usageTotals) HasUsageFields() bool {
	return t.cacheFields() == cacheFieldsAll
}

func (t usageTotals) cacheFields() int {
	if !t.fieldsObserved && t.Seen {
		return cacheFieldsAll
	}
	fields := cacheFieldsNone
	if t.seenRead {
		fields |= cacheFieldsRead
	}
	if t.seenWrite {
		fields |= cacheFieldsWrite
	}
	if t.seenContext {
		fields |= cacheFieldsContext
	}
	return fields
}

func requestCacheTTL(body []byte, adapter string) string {
	if adapter != adapterResponses || !bytes.Contains(body, []byte(`"prompt_cache_options"`)) {
		return ""
	}
	var request struct {
		PromptCacheOptions *struct {
			TTL string `json:"ttl"`
		} `json:"prompt_cache_options"`
	}
	if json.Unmarshal(body, &request) != nil || request.PromptCacheOptions == nil {
		return ""
	}
	return request.PromptCacheOptions.TTL
}
