package dispatchjob

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"mindfs/internal/dispatch"
)

type fakeAdapter struct {
	name         string
	model        string
	preflightErr error
	result       dispatch.DispatchResult
}

func (f *fakeAdapter) Name() string { return f.name }

func (f *fakeAdapter) Manifest() dispatch.Manifest {
	return dispatch.Manifest{
		Harness: f.name,
		Entries: map[string]dispatch.ManifestEntry{f.model: {ID: f.model}},
	}
}

func (f *fakeAdapter) Preflight(_ context.Context, _ dispatch.Env, _ string, _ dispatch.AdapterOptions) (dispatch.PreflightInfo, error) {
	if f.preflightErr != nil {
		return dispatch.PreflightInfo{}, f.preflightErr
	}
	return dispatch.PreflightInfo{Version: "test", Binary: "/bin/fake", Agent: f.name}, nil
}

func (f *fakeAdapter) Dispatch(_ context.Context, _ dispatch.Env, req dispatch.DispatchRequest) (dispatch.DispatchResult, error) {
	res := f.result
	if res.SelectedModel == "" {
		res.SelectedModel = req.Model
	}
	if res.ReplyText == "" {
		res.ReplyText = req.Prompt
	}
	return res, nil
}

func okService(t *testing.T) *Service {
	t.Helper()
	return NewService(Options{
		Registry: map[string]dispatch.Adapter{
			"fake": &fakeAdapter{name: "fake", model: "fake-model"},
		},
	})
}

func TestJobLifecycleCompletesWithReceipt(t *testing.T) {
	svc := okService(t)
	view, err := svc.Submit(Request{Harness: "fake", Model: "fake-model", Prompt: "pong"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if view.JobID == "" || view.Status != "running" {
		t.Fatalf("unexpected submit view: %+v", view)
	}

	done, ok := svc.Get(view.JobID, 5*time.Second)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.Status != "completed" {
		t.Fatalf("status = %q, want completed", done.Status)
	}
	if done.ExitCode != dispatch.ExitOK {
		t.Fatalf("exit = %d, want 0 (error %q)", done.ExitCode, done.Error)
	}
	var receipt map[string]any
	if err := json.Unmarshal(done.Receipt, &receipt); err != nil {
		t.Fatalf("receipt is not JSON: %v", err)
	}
	if receipt["status"] != "ok" {
		t.Fatalf("receipt status = %v", receipt["status"])
	}
	if receipt["reply_text"] != "pong" {
		t.Fatalf("reply_text = %v", receipt["reply_text"])
	}
	if done.EndedAt == "" {
		t.Fatal("ended_at not set")
	}
}

func TestSubmitRejectsUnknownModelBeforeRunning(t *testing.T) {
	svc := okService(t)
	view, err := svc.Submit(Request{Harness: "fake", Model: "not-listed", Prompt: "x"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	done, _ := svc.Get(view.JobID, 5*time.Second)
	if done.ExitCode != dispatch.ExitUnsupportedModel {
		t.Fatalf("exit = %d, want %d", done.ExitCode, dispatch.ExitUnsupportedModel)
	}
}

func TestSubmitRejectsUnknownHarness(t *testing.T) {
	svc := okService(t)
	view, err := svc.Submit(Request{Harness: "nope", Model: "fake-model", Prompt: "x"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	done, _ := svc.Get(view.JobID, 5*time.Second)
	if done.ExitCode != dispatch.ExitUnknownHarness {
		t.Fatalf("exit = %d, want %d", done.ExitCode, dispatch.ExitUnknownHarness)
	}
}

func TestSubmitValidation(t *testing.T) {
	svc := okService(t)
	cases := []Request{
		{Harness: "", Model: "fake-model", Prompt: "x"},
		{Harness: "fake", Model: "", Prompt: "x"},
		{Harness: "fake", Model: "fake-model", Prompt: "   "},
		{Harness: "fake", Model: "fake-model", Prompt: "-"},
		{Harness: "fake", Model: "fake-model", Prompt: "x", Timeout: "999ms"},
		{Harness: "fake", Model: "fake-model", Prompt: "x", Timeout: "7h"},
		{Harness: "fake", Model: "fake-model", Prompt: "x", Timeout: "abc"},
	}
	for _, req := range cases {
		if _, err := svc.Submit(req); err == nil {
			t.Fatalf("expected validation error for %+v", req)
		}
	}
}

func TestSubmitRejectsUnregisteredRoot(t *testing.T) {
	svc := okService(t)
	_, err := svc.Submit(Request{Harness: "fake", Model: "fake-model", Prompt: "x", RootID: "missing"})
	if err == nil {
		t.Fatal("expected unregistered root to be rejected")
	}
}

func TestSubmitAcceptsRegisteredRoot(t *testing.T) {
	svc := NewService(Options{
		Registry: map[string]dispatch.Adapter{"fake": &fakeAdapter{name: "fake", model: "fake-model"}},
		RootPath: func(id string) (string, bool) {
			if id == "proj" {
				return t.TempDir(), true
			}
			return "", false
		},
	})
	view, err := svc.Submit(Request{Harness: "fake", Model: "fake-model", Prompt: "x", RootID: "proj"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if done, _ := svc.Get(view.JobID, 5*time.Second); done.ExitCode != dispatch.ExitOK {
		t.Fatalf("exit = %d", done.ExitCode)
	}
}

func TestGetUnknownJob(t *testing.T) {
	svc := okService(t)
	if _, ok := svc.Get("nope", 0); ok {
		t.Fatal("unknown job should not be found")
	}
}

func TestCompletedJobsAreEvicted(t *testing.T) {
	svc := okService(t)
	svc.max = 1
	svc.ttl = 0
	first, err := svc.Submit(Request{Harness: "fake", Model: "fake-model", Prompt: "a"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Get(first.JobID, 5*time.Second)
	second, err := svc.Submit(Request{Harness: "fake", Model: "fake-model", Prompt: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if second.JobID == first.JobID {
		t.Fatal("expected distinct job ids")
	}
	svc.Get(second.JobID, 5*time.Second)
	if _, ok := svc.Get(first.JobID, 0); ok {
		t.Fatal("oldest completed job should have been evicted")
	}
}

func TestPreflightFailureIsSurfaced(t *testing.T) {
	svc := NewService(Options{
		Registry: map[string]dispatch.Adapter{
			"fake": &fakeAdapter{name: "fake", model: "fake-model", preflightErr: errors.New("no credentials")},
		},
	})
	view, err := svc.Submit(Request{Harness: "fake", Model: "fake-model", Prompt: "x"})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	done, ok := svc.Get(view.JobID, 5*time.Second)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.ExitCode == dispatch.ExitOK {
		t.Fatalf("preflight failure should not exit 0: %+v", done)
	}
	var receipt map[string]any
	if err := json.Unmarshal(done.Receipt, &receipt); err != nil {
		t.Fatalf("receipt is not JSON: %v", err)
	}
	if receipt["error"] == nil || receipt["error"] == "" {
		t.Fatalf("receipt should carry the preflight error: %+v", receipt)
	}
}
