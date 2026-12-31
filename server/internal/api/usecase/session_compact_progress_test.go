package usecase

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/fs"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

func TestLC88SubagentCompactProgressAndHistory(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		wantHistory  bool
	}{
		{"codex progress", "running", false},
		{"codex complete", "complete", true},
		{"claude auto", "auto", true},
		{"claude manual", "manual", true},
		{"legacy empty", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m := newLiveTailTestManager(t)
			ctx := context.Background()
			child, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			runtime := &fakeUsecaseAgentSession{id: "child"}
			var received []agenttypes.CompactNotice
			finish := attachBackgroundSessionUpdates(ctx, subagentSessionInput{Agent: "codex", Manager: m, OnUpdate: func(_ string, event agenttypes.Event) {
				if n, ok := event.Data.(agenttypes.CompactNotice); event.Type == agenttypes.EventTypeCompact && ok {
					received = append(received, n)
				}
			}}, child, runtime)
			runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeCompact, Data: agenttypes.CompactNotice{ID: "c", Status: tc.status}})
			runtime.emit(agenttypes.Event{Type: agenttypes.EventTypeMessageChunk, Data: agenttypes.MessageChunk{Content: "answer"}})
			finish()
			if len(received) != 1 || received[0].Status != tc.status {
				t.Errorf("forwarded compact: %#v", received)
			}
			aux, err := m.GetExchangeAux(ctx, child.Key, 0)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, group := range aux {
				for _, a := range group {
					if a.Compact != nil {
						count++
					}
				}
			}
			want := 0
			if tc.wantHistory {
				want = 1
			}
			if count != want {
				t.Errorf("persisted compact count = %d, want %d", count, want)
			}
		})
	}
}

type lc88Registry struct {
	*routerStepsRegistry
	tracker *HygieneTracker
}

func (r *lc88Registry) SessionHygiene() *HygieneTracker { return r.tracker }

func TestLC88MainCompactCallback(t *testing.T) {
	for _, tc := range []struct{ complete, auto bool }{{false, false}, {true, false}, {false, true}} {
		complete := tc.complete
		t.Run(fmt.Sprintf("complete=%v/auto=%v", complete, tc.auto), func(t *testing.T) {
			root := fs.NewRootInfo("root", "root", t.TempDir())
			manager := session.NewManager(root)
			current, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(t.TempDir(), "codex")
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ack := filepath.Join(t.TempDir(), "ack")
			t.Setenv("LC88_BINARY", binary)
			t.Setenv("LC88_ACK", ack)
			t.Setenv("LC88_COMPLETE", fmt.Sprint(complete))
			if err := os.WriteFile(script, []byte("#!/bin/sh\nexec \"$LC88_BINARY\" -test.run=^TestLC88HelperProcess$\n"), 0700); err != nil {
				t.Fatal(err)
			}

			pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: script}}})
			defer pool.CloseAll()
			tracker := NewHygieneTracker(hygieneConfig())
			seedActive(tracker, root.ID, current.Key, 3)
			service := &Service{Registry: &lc88Registry{routerStepsRegistry: &routerStepsRegistry{root: root, manager: manager, pool: pool}, tracker: tracker}}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var statuses []string
			seen := 0
			onUpdate := func(e agenttypes.Event) {
				if n, ok := e.Data.(agenttypes.CompactNotice); e.Type == agenttypes.EventTypeCompact && ok {
					statuses = append(statuses, n.Status)
					if n.Status == "running" {
						if err := os.WriteFile(ack, []byte("ok"), 0600); err != nil {
							t.Errorf("ack: %v", err)
						}
					}
				}
			}
			if tc.auto {
				oldGrace := hygieneCompactGrace
				hygieneCompactGrace = 0
				t.Cleanup(func() { hygieneCompactGrace = oldGrace })
				service.hygieneSend = func(ctx context.Context, in SendMessageInput) error {
					original := in.onCompactSeen
					in.onCompactSeen = func() { seen++; original() }
					in.Content = "test"
					in.OnUpdate = onUpdate
					if err := service.SendMessage(ctx, in); err != nil {
						return err
					}
					return errors.New("simulated stream failure")
				}
				service.runHygieneAutoCompact(SendMessageInput{RootID: root.ID, Key: current.Key, Agent: "codex"})
				view := tracker.Snapshot(root.ID, current.Key, "codex", 200000, 200000)
				if !view.AutoFailed || view.CompactError == "" {
					t.Errorf("progress followed by failure reported as success: %+v", view)
				}
			} else {
				err = service.SendMessage(ctx, SendMessageInput{RootID: root.ID, Key: current.Key, Agent: "codex", Content: "test", onCompactSeen: func() { seen++ }, OnUpdate: onUpdate})
				if err != nil {
					t.Fatal(err)
				}
			}

			running, completed := 0, 0
			for _, status := range statuses {
				switch status {
				case "running":
					running++
				case "complete":
					completed++
				default:
					t.Errorf("unexpected status %q", status)
				}
			}
			wantCompleted := 0
			if complete {
				wantCompleted = 1
			}
			if running == 0 || completed != wantCompleted {
				t.Errorf("forwarded statuses = %v", statuses)
			}

			count := 0
			aux, err := manager.GetExchangeAux(ctx, current.Key, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, group := range aux {
				for _, a := range group {
					if a.Compact != nil {
						count++
					}
				}
			}
			expected := 0
			if complete {
				expected = 1
			}
			if count != expected || seen != expected {
				t.Errorf("persisted=%d callback=%d, want %d", count, seen, expected)
			}
			tracker.mu.Lock()
			rec := tracker.records[hygieneScope(root.ID, current.Key)]
			stale := rec != nil && rec.contextStale
			active := float64(0)
			if rec != nil {
				active = rec.activeSeconds
			}
			tracker.mu.Unlock()
			if stale != complete || (complete && active != 0) || (!complete && active == 0) {
				t.Errorf("stale=%v active=%v complete=%v", stale, active, complete)
			}
		})
	}
}

// The helper resends the started frame until the real client callback acknowledges
// it, so the fixture does not race the SDK's subscription setup.
func TestLC88HelperProcess(t *testing.T) {
	ack := os.Getenv("LC88_ACK")
	if ack == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	send := func(v any) {
		if out.Encode(v) != nil {
			os.Exit(2)
		}
	}
	for scanner.Scan() {
		var req struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(3)
		}
		if req.ID == nil {
			continue
		}
		result := map[string]any{}
		if req.Method == "thread/start" {
			result["thread"] = map[string]any{"id": "th"}
		}
		if req.Method == "turn/start" {
			result["turn"] = map[string]any{"id": "tu"}
		}
		send(map[string]any{"id": *req.ID, "result": result})
		if req.Method != "turn/start" {
			continue
		}
		item := map[string]any{"type": "contextCompaction", "id": "cmp"}
		params := map[string]any{"threadId": "th", "turnId": "tu", "item": item}
		deadline := time.NewTimer(5 * time.Second)
		ticker := time.NewTicker(5 * time.Millisecond)
	repeat:
		for {
			send(map[string]any{"method": "item/started", "params": params})
			select {
			case <-deadline.C:
				os.Exit(4)
			case <-ticker.C:
			}
			if _, err := os.Stat(ack); err == nil {
				break repeat
			}
		}
		ticker.Stop()
		deadline.Stop()
		if os.Getenv("LC88_COMPLETE") == "true" {
			send(map[string]any{"method": "item/completed", "params": params})
		}
		send(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "th", "turn": map[string]any{"id": "tu", "status": "completed"}}})
	}
	os.Exit(0)
}
