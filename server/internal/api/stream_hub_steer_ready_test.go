package api

import (
	"testing"
	"time"
)

func TestCodexReadyRechecksOnlyCurrentUneditedQueue(t *testing.T) {
	for _, scenario := range []string{"ready", "edit", "freeze", "other execution", "changed model", "manual", "question", "changed effort", "changed service", "attachment"} {
		t.Run(scenario, func(t *testing.T) {
			h := NewStreamHub()
			h.reserveOrQueueSessionMessage("r", "k", "", QueuedUserMessage{ID: "initial"})
			execution := h.currentExecution("k")
			q := QueuedUserMessage{webChat: true, ID: "q", PendingUserMessage: PendingUserMessage{Agent: "codex", Content: "follow-up", Model: "astra", Effort: "high", FastService: "on"}}
			switch scenario {
			case "changed model":
				q.Model = "terra"
			case "changed effort":
				q.Effort = "low"
			case "changed service":
				q.FastService = "off"
			case "attachment":
				q.Content = "[file: a.png]"
			}
			h.reserveOrQueueSessionMessageAuto("r", "k", "", q, scenario != "manual")
			q.ID = "next"
			h.reserveOrQueueSessionMessageAuto("r", "k", "", q, true)
			u, id := h.SetPendingUserAt("r", "k", "", "codex", "astra", "", "", "high", "on", false, "original", time.Now(), 3)
			request := *u
			request.Model = ""
			h.allowChatSteer("k", id, request)
			switch scenario {
			case "edit":
				h.UpdateQueuedSessionMessage("k", "q", "new")
			case "freeze":
				h.FreezeQueuedSessionMessages("k")
			case "other execution":
				execution = "old"
			case "question":
				h.pendingSessions["k"].AwaitingAnswer = true
			}
			target := &chatSteerTarget{root: "r", turn: id}
			first, _ := h.bindReadyCodex("r", "k", execution, target)
			if scenario != "ready" {
				if first != nil {
					t.Fatal("unexpected claim")
				}
				_, rows, _ := h.queueSnapshot("k")
				if len(rows) != 2 || (rows[0].SteerToken != "") != (scenario == "manual") {
					t.Fatal(rows)
				}
				return
			}
			if first == nil || first.ID != "q" || first.Placement == nil || first.Placement.MindFSID != id || first.Placement.UserSeq != 3 {
				t.Fatal(first)
			}
			if duplicate, _ := h.bindReadyCodex("r", "k", execution, target); duplicate != nil {
				t.Fatal("duplicate")
			}
			h.finishChatSteer("r", "k", *first, "confirmed")
			second, ok := h.claimNextAutoSteer("r", "k")
			if !ok || second.ID != "next" || second.steer == first.steer {
				t.Fatal(second)
			}
		})
	}
}

func TestCodexResolvedDefaultIsNotWildcard(t *testing.T) {
	h, item := steerFixture(t)
	h.RemoveQueuedSessionMessage("k", "q")
	item.Model = ""
	item.steerDefaults = &PendingUserMessage{Model: "different"}
	if _, _, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", item, true); claimed != nil {
		t.Fatal("default selects another model")
	}
	h.RemoveQueuedSessionMessage("k", "q")
	item.steerDefaults.Model = "m"
	if _, _, claimed := h.reserveOrQueueSessionMessageAuto("r", "k", "", item, true); claimed == nil {
		t.Fatal("equivalent default not claimed")
	}
}
