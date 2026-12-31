package session

import (
	"context"
	"testing"
	"time"
)

func TestSessionWakeLifecycle(t *testing.T) {
	m, _, key := newDeliveryTestManager(t)
	ctx := context.Background()
	w := SessionWake{ID: "wake-1", DueAt: time.Now().UTC(), Prompt: "hello", Status: "waiting", UserID: "account", Binding: "path"}
	if ok, err := m.PutSessionWake(ctx, key, w); err != nil || !ok {
		t.Fatalf("put: %v %v", ok, err)
	}
	if ok, err := m.PutSessionWake(ctx, key, w); err != nil || ok {
		t.Fatalf("duplicate: %v %v", ok, err)
	}
	if ok, err := m.TransitionSessionWake(ctx, key, "wrong", "waiting", "cancelled", ""); err != nil || ok {
		t.Fatalf("wrong id: %v %v", ok, err)
	}
	if ok, err := m.TransitionSessionWake(ctx, key, w.ID, "waiting", "submitted", ""); err != nil || !ok {
		t.Fatalf("submit: %v %v", ok, err)
	}
	got, err := m.GetSessionWake(ctx, key)
	if err != nil || got == nil || got.Status != "submitted" || got.UserID != "account" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if ok, err := m.TransitionSessionWake(ctx, key, w.ID, "submitted", "completed", ""); err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	if ok, err := m.PutSessionWake(ctx, key, w); err != nil || !ok {
		t.Fatalf("replace terminal: %v %v", ok, err)
	}
}

func TestDeleteSessionRemovesWake(t *testing.T) {
	m, _, key := newDeliveryTestManager(t)
	ctx := context.Background()
	w := SessionWake{ID: "id", DueAt: time.Now(), Prompt: "private", Status: "waiting", UserID: "u", Binding: "b"}
	if ok, err := m.PutSessionWake(ctx, key, w); err != nil || !ok {
		t.Fatalf("put: %v %v", ok, err)
	}
	if err := m.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	got, err := m.GetSessionWake(ctx, key)
	if err != nil || got != nil {
		t.Fatalf("after delete: %+v %v", got, err)
	}
}

func TestSessionWakeCancelRacesSubmission(t *testing.T) {
	m, _, key := newDeliveryTestManager(t)
	ctx := t.Context()
	w := SessionWake{ID: "wake", Status: "waiting", DueAt: time.Now(), UserID: "u"}
	if ok, err := m.PutSessionWake(ctx, key, w); err != nil || !ok {
		t.Fatalf("put: %v %v", ok, err)
	}
	start := make(chan struct{})
	result := make(chan bool, 2)
	for _, state := range []string{"cancelled", "submitted"} {
		go func() {
			<-start
			ok, err := m.TransitionSessionWake(ctx, key, w.ID, "waiting", state, "")
			if err != nil {
				t.Errorf("transition to %s: %v", state, err)
			}
			result <- ok
		}()
	}
	close(start)
	if (<-result) == (<-result) {
		t.Fatal("exactly one of cancellation and submission must succeed")
	}
}

func TestWakeDiscoverySerializesWithManager(t *testing.T) {
	m, _, _ := newDeliveryTestManager(t)
	m.mu.Lock()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		_, err := m.HasActiveSessionWakeOnDisk(context.Background(), "account")
		done <- err
	}()
	<-started
	select {
	case err := <-done:
		m.mu.Unlock()
		t.Fatalf("discovery bypassed manager lock: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	m.mu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("discovery did not resume")
	}
}
