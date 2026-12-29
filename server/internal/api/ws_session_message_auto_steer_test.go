package api

import "testing"

func TestChatAutoSteerOptOutKeepsManualTicketBehindCurrentSteer(t *testing.T) {
	for _, disableAutoSteer := range []bool{false, true} {
		name := "default"
		if disableAutoSteer {
			name = "opt-out"
		}
		t.Run(name, func(t *testing.T) {
			h, queued := steerFixture(t)
			first, ok := h.claimChatSteer("r", "k", queued.ID, queued.SteerToken, queued.SteerMode)
			if !ok {
				t.Fatal("claim first steer")
			}
			followup := first
			followup.ID = "followup"
			followup.Content = "followup addition"
			followup.SteerState = ""
			followup.SteerToken = ""
			followup.steer = &chatSteerTarget{root: "r", turn: first.steer.turn}
			job := sessionMessageJob{webChat: true, DisableAutoSteer: disableAutoSteer}
			queue, wasQueued, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", followup, sessionMessageAutoSteerEnabled(job))
			if !wasQueued || claimed != nil || len(queue) != 2 || queue[1].SteerState != "" {
				t.Fatalf("follow-up was not held behind current steer: %#v", queue)
			}

			h.finishChatSteer("r", "k", first, "confirmed")
			if disableAutoSteer {
				if _, autoClaimed := h.claimNextAutoSteer("r", "k"); autoClaimed {
					t.Fatal("opt-out follow-up was auto-claimed")
				}
				_, next, _ := h.queueSnapshot("k")
				if len(next) != 1 || next[0].ID != "followup" || next[0].SteerToken == "" || next[0].SteerState != "" {
					t.Fatalf("opt-out did not retain a manual ticket: %#v", next)
				}
				if _, ok := h.claimChatSteer("r", "k", "followup", next[0].SteerToken, next[0].SteerMode); !ok {
					t.Fatal("manual claim of opt-out ticket failed")
				}
				return
			}

			if next, autoClaimed := h.claimNextAutoSteer("r", "k"); !autoClaimed || next.ID != "followup" {
				t.Fatalf("default follow-up was not auto-claimed: %#v, %v", next, autoClaimed)
			}
		})
	}
}

func TestDisableChatAutoSteerOnlyReadsExplicitOptOut(t *testing.T) {
	tests := []struct {
		name    string
		payload map[string]any
		want    bool
	}{
		{name: "legacy message keeps automatic append"},
		{name: "explicit false keeps automatic append", payload: map[string]any{"disable_auto_steer": false}},
		{name: "explicit true disables automatic append", payload: map[string]any{"disable_auto_steer": true}, want: true},
		{name: "unrelated fields do not disable automatic append", payload: map[string]any{"type": "chat", "content": "hello"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := disableChatAutoSteer(test.payload); got != test.want {
				t.Fatalf("disableChatAutoSteer() = %v, want %v", got, test.want)
			}
		})
	}
}
