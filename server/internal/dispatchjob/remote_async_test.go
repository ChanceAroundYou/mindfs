package dispatchjob

import (
	"strings"
	"testing"
	"time"

	"mindfs/internal/dispatch"
)

func TestSubmitLocalReturnsImmediateRunningReceipt(t *testing.T) {
	svc := okService(t)
	got := SubmitLocal(svc, RemoteRequest{
		Node:   "local",
		Origin: "home",
		Body:   Request{Harness: "fake", Model: "fake-model", Prompt: "hello"},
	})
	if got["status"] != "running" {
		t.Fatalf("status = %v, want running", got["status"])
	}
	id, _ := got["job_id"].(string)
	if strings.TrimSpace(id) == "" {
		t.Fatalf("job_id missing from immediate receipt: %+v", got)
	}
	if got["executed_on"] != "local" || got["origin_node"] != "home" {
		t.Fatalf("metadata missing: %+v", got)
	}
}

func TestPollLocalReachesCompletedReceipt(t *testing.T) {
	svc := okService(t)
	rr := RemoteRequest{
		Node:   "local",
		Origin: "home",
		Body:   Request{Harness: "fake", Model: "fake-model", Prompt: "hello"},
	}
	sub := SubmitLocal(svc, rr)
	id, _ := sub["job_id"].(string)
	if id == "" {
		t.Fatalf("no job id: %+v", sub)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := PollLocal(svc, rr, id, 50*time.Millisecond)
		if got["status"] != "running" {
			if got["status"] != "ok" {
				t.Fatalf("terminal status = %v (%v), want ok", got["status"], got["error"])
			}
			if intOf(got["exit_code"]) != dispatch.ExitOK {
				t.Fatalf("exit = %v (%v)", got["exit_code"], got["error"])
			}
			if got["job_id"] != id {
				t.Fatalf("job_id = %v, want %s", got["job_id"], id)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("dispatch did not complete within deadline")
		}
	}
}

// TestPollGiveUpDoesNotCancelJob proves that stopping the poll loop (the CLI's
// --timeout budget running out) leaves the target-side job running. Polling is a
// read; only an explicit Cancel ends the job.
func TestPollGiveUpDoesNotCancelJob(t *testing.T) {
	adapter := &blockingAdapter{started: make(chan struct{})}
	svc := NewService(Options{Registry: map[string]dispatch.Adapter{"block": adapter}})
	rr := RemoteRequest{
		Node:   "local",
		Origin: "home",
		Body:   Request{Harness: "block", Model: "slow-model", Prompt: "hello"},
	}
	sub := SubmitLocal(svc, rr)
	id, _ := sub["job_id"].(string)
	if id == "" {
		t.Fatalf("no job id: %+v", sub)
	}
	<-adapter.started

	// One poll that does not complete; the caller then "gives up" (budget
	// exhausted) without polling to completion.
	if got := PollLocal(svc, rr, id, 0); got["status"] != "running" {
		t.Fatalf("poll status = %v, want running", got["status"])
	}
	job, ok := svc.Get(id, 0)
	if !ok {
		t.Fatal("job disappeared after the caller stopped polling")
	}
	if job.Status != "running" {
		t.Fatalf("job status = %q, want running (polling must not cancel)", job.Status)
	}
	if job.Canceled {
		t.Fatal("polling canceled the job; it must keep running on timeout")
	}

	// Cleanup: an explicit cancel is the only thing that should end the job.
	if _, ok := svc.Cancel(id); !ok {
		t.Fatal("explicit cancel failed")
	}
}
