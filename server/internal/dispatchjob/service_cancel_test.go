package dispatchjob

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/internal/dispatch"
)

// blockingAdapter holds the turn until its context is canceled, like a real
// harness turn. It reports the same status tokens the turn adapter uses.
type blockingAdapter struct {
	started chan struct{}
	once    sync.Once
}

func (b *blockingAdapter) Name() string { return "block" }
func (b *blockingAdapter) Manifest() dispatch.Manifest {
	return dispatch.Manifest{Harness: "block", Entries: map[string]dispatch.ManifestEntry{"slow-model": {ID: "slow-model"}}}
}
func (b *blockingAdapter) Preflight(context.Context, dispatch.Env, string, dispatch.AdapterOptions) (dispatch.PreflightInfo, error) {
	return dispatch.PreflightInfo{Version: "t", Binary: "/bin/fake", Agent: "block"}, nil
}
func (b *blockingAdapter) Dispatch(ctx context.Context, _ dispatch.Env, req dispatch.DispatchRequest) (dispatch.DispatchResult, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	status := "dispatch_failed"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		status = "dispatch_timeout"
	}
	return dispatch.DispatchResult{SelectedModel: req.Model},
		dispatch.NewTurnError(dispatch.ExitDispatchFailed, status, "stopped: "+ctx.Err().Error())
}

func blockingService(t *testing.T) (*Service, *blockingAdapter) {
	t.Helper()
	adapter := &blockingAdapter{started: make(chan struct{})}
	svc := NewService(Options{Registry: map[string]dispatch.Adapter{"block": adapter}})
	return svc, adapter
}

func receiptStatus(t *testing.T, raw []byte) string {
	t.Helper()
	var receipt struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatalf("receipt is not JSON: %v\n%s", err, raw)
	}
	return receipt.Status
}

func TestCancelStopsRunningJob(t *testing.T) {
	svc, adapter := blockingService(t)
	view, err := svc.Submit(Request{Harness: "block", Model: "slow-model", Prompt: "x", Timeout: "5m"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	select {
	case <-adapter.started:
	case <-time.After(5 * time.Second):
		t.Fatal("adapter never started")
	}
	canceled, ok := svc.Cancel(view.JobID)
	if !ok || !canceled.Canceled {
		t.Fatalf("cancel view = %+v ok=%v", canceled, ok)
	}
	done, ok := svc.Get(view.JobID, 5*time.Second)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.Status != "completed" || !done.Canceled {
		t.Fatalf("view = %+v", done)
	}
	if done.ExitCode != dispatch.ExitDispatchFailed {
		t.Fatalf("exit = %d, want %d", done.ExitCode, dispatch.ExitDispatchFailed)
	}
	if got := receiptStatus(t, done.Receipt); got != "dispatch_failed" {
		t.Fatalf("receipt status = %q, want dispatch_failed", got)
	}
}

func TestCancelOfFinishedJobIsNoop(t *testing.T) {
	svc := okService(t)
	view, err := svc.Submit(Request{Harness: "fake", Model: "fake-model", Prompt: "x"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if _, ok := svc.Get(view.JobID, 5*time.Second); !ok {
		t.Fatal("job disappeared")
	}
	done, ok := svc.Cancel(view.JobID)
	if !ok {
		t.Fatal("finished job should still be found")
	}
	if done.Canceled || done.ExitCode != dispatch.ExitOK {
		t.Fatalf("cancel changed a finished job: %+v", done)
	}
	if _, ok := svc.Cancel("missing"); ok {
		t.Fatal("unknown job should report not found")
	}
}

func TestJobTimeoutMapsToDispatchTimeout(t *testing.T) {
	svc, _ := blockingService(t)
	view, err := svc.Submit(Request{Harness: "block", Model: "slow-model", Prompt: "x", Timeout: "1s"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	done, ok := svc.Get(view.JobID, 10*time.Second)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.ExitCode != dispatch.ExitDispatchFailed {
		t.Fatalf("exit = %d, want %d", done.ExitCode, dispatch.ExitDispatchFailed)
	}
	if got := receiptStatus(t, done.Receipt); got != "dispatch_timeout" {
		t.Fatalf("receipt status = %q, want dispatch_timeout", got)
	}
	if done.Canceled {
		t.Fatalf("timeout must not be reported as caller cancel: %+v", done)
	}
}

func TestRunningJobBeyondTimeoutIsReclaimed(t *testing.T) {
	adapter := &blockingAdapter{started: make(chan struct{})}
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	svc := NewService(Options{
		Registry: map[string]dispatch.Adapter{"block": adapter},
		Now:      clock,
	})
	view, err := svc.Submit(Request{Harness: "block", Model: "slow-model", Prompt: "x", Timeout: "6h"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	select {
	case <-adapter.started:
	case <-time.After(5 * time.Second):
		t.Fatal("adapter never started")
	}
	clockMu.Lock()
	now = now.Add(6*time.Hour + reclaimGrace + time.Minute)
	clockMu.Unlock()

	done, ok := svc.Get(view.JobID, 0)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.Status != "completed" || done.ExitCode != dispatch.ExitDispatchFailed {
		t.Fatalf("reclaimed view = %+v", done)
	}
	if !strings.Contains(done.Error, "reclaimed") {
		t.Fatalf("error = %q", done.Error)
	}
	if len(done.Receipt) != 0 {
		t.Fatalf("reclaimed job must not invent a receipt: %s", done.Receipt)
	}
}

func TestJobLimitRejectsWhenAllRunning(t *testing.T) {
	svc, _ := blockingService(t)
	svc.max = 1
	first, err := svc.Submit(Request{Harness: "block", Model: "slow-model", Prompt: "x", Timeout: "5m"})
	if err != nil {
		t.Fatalf("first submit: %v", err)
	}
	if _, err := svc.Submit(Request{Harness: "block", Model: "slow-model", Prompt: "y", Timeout: "5m"}); err == nil {
		t.Fatal("second submit should be rejected while the store is full of running jobs")
	}
	svc.Cancel(first.JobID)
	if _, ok := svc.Get(first.JobID, 5*time.Second); !ok {
		t.Fatal("first job disappeared")
	}
}

func TestRunLocalCancelEndsWithTargetReceipt(t *testing.T) {
	adapter := &blockingAdapter{started: make(chan struct{})}
	svc := NewService(Options{Registry: map[string]dispatch.Adapter{"block": adapter}})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-adapter.started
		cancel()
	}()
	start := time.Now()
	out := RunLocal(ctx, svc, RemoteRequest{
		Node:   "home",
		Origin: "pc",
		Body:   Request{Harness: "block", Model: "slow-model", Prompt: "x", Timeout: "5m"},
	})
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("local cancel took %v", elapsed)
	}
	if out["status"] != "dispatch_failed" {
		t.Fatalf("receipt status = %v", out["status"])
	}
}

func TestRunRemoteCancelNotifiesTarget(t *testing.T) {
	canceled := make(chan string, 1)
	doer := &fakeDoer{
		post: func() (int, []byte, error) {
			return 202, []byte(`{"job_id":"j9","status":"running"}`), nil
		},
		get: func(string) (int, []byte, error) {
			return 200, []byte(`{"job_id":"j9","status":"running"}`), nil
		},
		cancel: func(path string) { canceled <- path },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	out := RunRemote(ctx, doer, RemoteOptions{NodeToken: "t"}, RemoteRequest{
		Node:   "fn",
		Origin: "home",
		Body:   Request{Harness: "block", Model: "slow-model", Prompt: "x", Timeout: "5m"},
	})
	select {
	case path := <-canceled:
		if path != "/api/dispatch/jobs/j9/cancel" {
			t.Fatalf("cancel path = %q", path)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("origin cancel was not forwarded to the target")
	}
	if out["status"] != "node_unreachable" {
		t.Fatalf("receipt status = %v", out["status"])
	}
	if out["job_id"] != "j9" {
		t.Fatalf("job id missing from origin receipt: %v", out)
	}
}
