package api

import (
	"context"
	"errors"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionWakeScheduleAndCancel(t *testing.T) {
	ctx := context.Background()
	app, root := newWorkflowAdapterTestApp(t)
	app.runtimeUserID = "wake-test"
	m, err := app.GetSessionManager(root)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "wake"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := app.ScheduleSessionWake(ctx, root, cur.Key, time.Hour, "continue")
	if err != nil || w.ID == "" {
		t.Fatalf("schedule: %+v %v", w, err)
	}
	if _, err = app.ScheduleSessionWake(ctx, root, cur.Key, time.Hour, "again"); !errors.Is(err, ErrSessionWakeConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err = app.CancelSessionWake(ctx, root, cur.Key, "wrong"); !errors.Is(err, ErrSessionWakeConflict) {
		t.Fatalf("wrong id: %v", err)
	}
	w, err = app.CancelSessionWake(ctx, root, cur.Key, w.ID)
	if err != nil || w.Status != "cancelled" {
		t.Fatalf("cancel: %+v %v", w, err)
	}
}

func TestSessionWakeAutomaticDeliveryAndRecovery(t *testing.T) {
	app, root, m := newWindowTestApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	counter := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("MINDFS_TEST_DELIVERY_COUNTER", counter)
	app.Agents = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "delivery-test", Command: binary, Protocol: agent.ProtocolACP, Args: []string{"-test.run=^TestDeliveryACPHelper$", "--", counter}}}})
	defer app.Agents.CloseAll()
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	cur, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "delivery-test", Name: "Wake"})
	if err != nil {
		t.Fatal(err)
	}
	key := cur.Key
	hub := app.GetSessionStreamHub()
	hub.SetPendingReply(root, key, "Wake")
	w, err := app.ScheduleSessionWake(ctx, root, key, 10*time.Millisecond, "continue")
	if err != nil {
		t.Fatal(err)
	}
	app.StartSessionWakes(ctx)
	time.Sleep(1200 * time.Millisecond)
	got, err := app.GetSessionWake(ctx, root, key)
	if err != nil || got.Status != "waiting" {
		t.Fatalf("busy: %+v %v", got, err)
	}
	hub.ClearSessionPending(key, "")
	if !pollLCTW(t, 12*time.Second, 50*time.Millisecond, func() bool {
		got, err = app.GetSessionWake(ctx, root, key)
		return err == nil && got.Status == "completed"
	}) {
		t.Fatalf("completion: %+v %v", got, err)
	}
	data, err := os.ReadFile(counter)
	if err != nil || string(data) != "1" {
		t.Fatalf("count: %q %v", data, err)
	}
	// A recovered submitted reservation with an existing started receipt is ambiguous, never replayed.
	second, err := app.ScheduleSessionWake(ctx, root, key, time.Hour, "again")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := m.TransitionSessionWake(ctx, key, second.ID, "waiting", "submitted", ""); err != nil || !ok {
		t.Fatalf("submitted %v %v", ok, err)
	}
	if _, err := m.ClaimDelivery(ctx, key, uiDeliveryID(second.ID)); err != nil {
		t.Fatal(err)
	}
	app.trackSessionWake(sessionWakeRef{root, key, second.ID, time.Time{}})
	if !pollLCTW(t, 5*time.Second, 50*time.Millisecond, func() bool {
		got, err = app.GetSessionWake(ctx, root, key)
		return err == nil && got.Status == "unknown"
	}) {
		t.Fatalf("ambiguous: %+v %v", got, err)
	}
	data, _ = os.ReadFile(counter)
	if string(data) != "1" {
		t.Fatalf("replayed %q (first %s)", data, w.ID)
	}
}

func TestSessionWakeRestartWithoutReceipt(t *testing.T) {
	app, root, m := newWindowTestApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	counter := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("MINDFS_TEST_DELIVERY_COUNTER", counter)
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "delivery-test", Command: binary, Protocol: agent.ProtocolACP, Args: []string{"-test.run=^TestDeliveryACPHelper$", "--", counter}}}})
	defer pool.CloseAll()
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	cur, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "delivery-test", Name: "Wake"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := app.ScheduleSessionWake(ctx, root, cur.Key, time.Hour, "recover")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := m.TransitionSessionWake(ctx, cur.Key, w.ID, "waiting", "submitted", ""); err != nil || !ok {
		t.Fatalf("submitted %v %v", ok, err)
	}
	recovered := &AppContext{Dirs: app.Dirs, Agents: pool}
	recovered.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	recovered.StartSessionWakes(ctx)
	var got *session.SessionWake
	if !pollLCTW(t, 12*time.Second, 50*time.Millisecond, func() bool {
		got, err = recovered.GetSessionWake(ctx, root, cur.Key)
		return err == nil && got.Status == "completed"
	}) {
		t.Fatalf("recovery: %+v %v", got, err)
	}
	if got.ID != w.ID {
		t.Fatalf("request id changed: %s != %s", got.ID, w.ID)
	}
	data, err := os.ReadFile(counter)
	if err != nil || string(data) != "1" {
		t.Fatalf("count: %q %v", data, err)
	}
	recoveredManager, err := recovered.GetSessionManager(root)
	if err != nil {
		t.Fatal(err)
	}
	current, err := recoveredManager.Get(ctx, cur.Key, 0)
	if err != nil || len(current.Exchanges) == 0 || current.Exchanges[0].Sender == nil || current.Exchanges[0].Sender.FromRole != "scheduled_wake" {
		t.Fatalf("provenance: %+v %v", current, err)
	}
}

func TestSessionWakeStaleDiscoveryRefUsesCurrentReservation(t *testing.T) {
	app, root, m := newWindowTestApp(t)
	ctx := context.Background()
	app.SetRuntimeContext(usecase.RuntimeContextConfig{}, "acct")
	cur, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Wake"})
	if err != nil {
		t.Fatal(err)
	}
	old, err := app.ScheduleSessionWake(ctx, root, cur.Key, time.Hour, "old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = app.CancelSessionWake(ctx, root, cur.Key, old.ID); err != nil {
		t.Fatal(err)
	}
	newer, err := app.ScheduleSessionWake(ctx, root, cur.Key, time.Hour, "new")
	if err != nil {
		t.Fatal(err)
	}
	stale := sessionWakeRef{root, cur.Key, old.ID, time.Time{}}
	app.mu.Lock()
	app.sessionWakeActive[wakeKey(root, cur.Key)] = stale
	app.mu.Unlock()
	app.processSessionWakes(ctx)
	app.mu.RLock()
	ref := app.sessionWakeActive[wakeKey(root, cur.Key)]
	app.mu.RUnlock()
	if ref.id != newer.ID || !ref.dueAt.Equal(newer.DueAt) {
		t.Fatalf("lost replacement: %+v", ref)
	}
}

func TestSessionWakeStartedReceiptWaitsForLiveTurn(t *testing.T) {
	app, root, m := newWindowTestApp(t)
	ctx := context.Background()
	app.SetRuntimeContext(usecase.RuntimeContextConfig{}, "acct")
	cur, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Wake"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := app.ScheduleSessionWake(ctx, root, cur.Key, time.Hour, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := m.TransitionSessionWake(ctx, cur.Key, w.ID, "waiting", "submitted", ""); err != nil || !ok {
		t.Fatalf("submit %v %v", ok, err)
	}
	if _, err = m.ClaimDelivery(ctx, cur.Key, uiDeliveryID(w.ID)); err != nil {
		t.Fatal(err)
	}
	hub := app.GetSessionStreamHub()
	hub.SetPendingReply(root, cur.Key, "Wake")
	ref := sessionWakeRef{root, cur.Key, w.ID, time.Time{}}
	if keep, err := app.processSessionWake(ctx, ref); err != nil || !keep {
		t.Fatalf("live: %v %v", keep, err)
	}
	if err = m.CompleteDelivery(ctx, cur.Key, uiDeliveryID(w.ID)); err != nil {
		t.Fatal(err)
	}
	if keep, err := app.processSessionWake(ctx, ref); err != nil || keep {
		t.Fatalf("completed: %v %v", keep, err)
	}
	got, err := m.GetSessionWake(ctx, cur.Key)
	if err != nil || got.Status != "completed" {
		t.Fatalf("state: %+v %v", got, err)
	}
}

func TestSessionWakeRejectsChangedNodeBinding(t *testing.T) {
	app, root, m := newWindowTestApp(t)
	ctx := context.Background()
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "first"}, "acct")
	cur, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "Wake"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := app.ScheduleSessionWake(ctx, root, cur.Key, time.Nanosecond, "hello")
	if err != nil {
		t.Fatal(err)
	}
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "second"}, "acct")
	if keep, err := app.processSessionWake(ctx, sessionWakeRef{root, cur.Key, w.ID, time.Time{}}); err != nil || keep {
		t.Fatalf("binding: %v %v", keep, err)
	}
	got, err := m.GetSessionWake(ctx, cur.Key)
	if err != nil || got.Status != "failed" || got.Error != "session binding changed" {
		t.Fatalf("state: %+v %v", got, err)
	}
}
