package types

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// ErrProjectProviderUnavailable identifies exhausted transient project provider responses.
var ErrProjectProviderUnavailable = errors.New("project provider unavailable")

type projectMetricsKey struct{}

func HasProjectMetrics(ctx context.Context) bool {
	m, _ := ctx.Value(projectMetricsKey{}).(*ProjectMetrics)
	return m != nil
}

// Per-turn counters only. No session identifiers, request data or tokens.
type ProjectMetrics struct {
	start                           time.Time
	requests, firstEvent, toolTotal atomic.Int64
}

func WithProjectMetrics(ctx context.Context, start time.Time) (context.Context, *ProjectMetrics) {
	m := &ProjectMetrics{start: start}
	return context.WithValue(ctx, projectMetricsKey{}, m), m
}

func CountProjectRequest(ctx context.Context) {
	if m, _ := ctx.Value(projectMetricsKey{}).(*ProjectMetrics); m != nil {
		m.requests.Add(1)
	}
}

func ObserveProjectEvent(ctx context.Context) {
	if m, _ := ctx.Value(projectMetricsKey{}).(*ProjectMetrics); m != nil {
		m.firstEvent.CompareAndSwap(0, time.Since(m.start).Nanoseconds())
	}
}

func (m *ProjectMetrics) RecordTool(start time.Time) {
	m.toolTotal.Add(time.Since(start).Nanoseconds())
}
func (m *ProjectMetrics) Requests() int64           { return m.requests.Load() }
func (m *ProjectMetrics) FirstEvent() time.Duration { return time.Duration(m.firstEvent.Load()) }
func (m *ProjectMetrics) ToolTotal() time.Duration  { return time.Duration(m.toolTotal.Load()) }
