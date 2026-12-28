package types

import (
	"context"
	"fmt"
	"sync/atomic"
)

type reviewOutputKey struct{}

// ReviewOutput counts only one independent review. Provider callbacks may run
// concurrently with RPC notifications. No payload or external label is stored.
type ReviewOutput struct {
	Requests, Strict, Completed, StreamErrors, Truncated atomic.Int64
	Deltas, Done, Terminal, RPC, Chunks                  reviewSizes
	Restored, Commentary, TurnDone                       atomic.Int64
	failure                                              atomic.Pointer[reviewFailure]
}

type reviewFailure struct {
	request     int64
	phase, kind string
}

// RecordFailure retains the first failure. Callers supply fixed labels only.
func (s *ReviewOutput) RecordFailure(request int64, phase, kind string) {
	s.failure.CompareAndSwap(nil, &reviewFailure{request, phase, kind})
}

type reviewSizes struct {
	count, bytes atomic.Int64
}

func (s *reviewSizes) Add(n int) {
	s.count.Add(1)
	s.bytes.Add(int64(n))
}

func (s *reviewSizes) String() string {
	return fmt.Sprintf("%d/%d", s.count.Load(), s.bytes.Load())
}

func WithReviewOutput(ctx context.Context, stats *ReviewOutput) context.Context {
	return context.WithValue(ctx, reviewOutputKey{}, stats)
}

func ReviewOutputFromContext(ctx context.Context) *ReviewOutput {
	stats, _ := ctx.Value(reviewOutputKey{}).(*ReviewOutput)
	return stats
}

func (s *ReviewOutput) String() string {
	out := fmt.Sprintf("requests=%d strict=%d completed=%d stream_errors=%d truncated=%d deltas=%s done=%s terminal=%s restored=%d commentary=%d rpc=%s turn_done=%d chunks=%s",
		s.Requests.Load(), s.Strict.Load(), s.Completed.Load(), s.StreamErrors.Load(), s.Truncated.Load(), &s.Deltas, &s.Done, &s.Terminal,
		s.Restored.Load(), s.Commentary.Load(), &s.RPC, s.TurnDone.Load(), &s.Chunks)
	if f := s.failure.Load(); f != nil {
		out += fmt.Sprintf(" error_request=%d error_phase=%s error_kind=%s", f.request, f.phase, f.kind)
	}
	return out
}
