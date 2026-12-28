package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/gorilla/websocket"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestActivityTimersAndReplay(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("root", "s", "", "", "", "", "", "", "", false, "hello")
	execution := h.currentExecution("s")
	emit := func(kind, id, status string, wake any) {
		meta := map[string]any{}
		if wake != nil {
			meta["wake_at_ms"] = wake
		}
		h.AppendStreamEvent("root", "s", StreamEvent{Type: kind, Data: agenttypes.ToolCall{CallID: id, Status: status, Meta: meta}})
	}
	first := time.Now().Add(time.Hour).UnixMilli()
	second := time.Now().Add(2 * time.Hour).UnixMilli()
	emit("tool_call", "one", "", nil)
	emit("tool_call_update", "one", "running", first)
	emit("tool_call", "two", "running", second)
	h.AppendStreamEvent("root", "s", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "scheduled"}})
	h.AppendStreamEvent("root", "s", StreamEvent{Type: "message_done", Data: agenttypes.MessageDone{}})
	activity := h.ListReplyingSessions()[0].Activity
	if activity.Kind != "scheduled_wait" || activity.WakeAtMS != first {
		t.Fatalf("activity = %+v", activity)
	}
	if !h.scheduledWaitProtected("s", execution, time.Now()) {
		t.Fatal("timer should protect watchdog")
	}
	emit("tool_call_update", "one", "pending", nil)
	emit("tool_call_update", "one", "running", first+int64(time.Hour/time.Millisecond))
	if got := h.ListReplyingSessions()[0].Activity.WakeAtMS; got != first {
		t.Fatalf("timer moved: %d", got)
	}
	h.mu.Lock()
	h.pendingSessions["s"].ReplyingList = nil // Simulates truncation of the entire timer start.
	h.replayStates[pendingClientKey("c", "s")] = &ClientReplayState{Status: ClientStreamStatusReplay}
	h.mu.Unlock()
	step := h.collectReplayStep("c", "s")
	if step.activity == nil || step.activity.WakeAtMS != first || step.executionID != execution {
		t.Fatalf("replay = %+v", step)
	}
	emit("tool_call_update", "one", "complete", nil)
	if got := h.ListReplyingSessions()[0].Activity.WakeAtMS; got != second {
		t.Fatalf("remaining timer = %d", got)
	}
	emit("tool_call_update", "two", "failed", nil)
	if h.scheduledWaitProtected("s", execution, time.Now()) {
		t.Fatal("terminal updates must revoke watchdog protection")
	}
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "waiting" {
		t.Fatalf("terminal activity = %q", got)
	}
	if h.scheduledWaitProtected("s", execution, time.Now()) {
		t.Fatal("finished timers protected watchdog")
	}
	h.SetPendingUser("root", "s", "", "", "", "", "", "", "", false, "next")
	if h.scheduledWaitProtected("s", execution, time.Now()) || h.ListReplyingSessions()[0].Activity.Kind != "waiting" {
		t.Fatal("activity crossed executions")
	}
}

func TestActivityTimerBoundsAndSubagents(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("root", "s", "", "", "", "", "", "", "", false, "x")
	exec := h.currentExecution("s")
	for _, value := range []any{int64(-1), 1.5, time.Now().Add(25 * time.Hour).UnixMilli(), "123"} {
		h.AppendStreamEvent("root", "s", StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{CallID: "bad", Status: "running", Meta: map[string]any{"wake_at_ms": value}}})
		if h.ListReplyingSessions()[0].Activity.Kind == "scheduled_wait" {
			t.Fatalf("accepted %v", value)
		}
	}
	h.AppendStreamEvent("root", "s", StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{CallID: "child", Status: "running", Meta: map[string]any{"parentToolUseId": "p", "wake_at_ms": time.Now().Add(time.Hour).UnixMilli()}}})
	if h.scheduledWaitProtected("s", exec, time.Now()) {
		t.Fatal("child activity protected parent")
	}
}

func TestActivityWatchdogProtectionExpires(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := newTurnUpdateTracker()
	done := make(chan struct{})
	defer close(done)
	protected := make(chan struct{})
	go watchSessionTurnIdle(ctx, cancel, tracker, 20*time.Millisecond, 5*time.Millisecond, "r", "s", "id", done, nil, func() bool {
		select {
		case <-protected:
			return false
		default:
			return true
		}
	})
	select {
	case <-ctx.Done():
		t.Fatal("cancelled while protected")
	case <-time.After(80 * time.Millisecond):
	}
	close(protected)
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("did not cancel after protection ended")
	}
}

func TestActivityDeadlineAndStaleExecution(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "", "", "", "", "", "", false, "first")
	old := h.currentExecution("s")
	wake := time.Now().Add(time.Minute).UnixMilli()
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{CallID: "timer", Status: "running", Meta: map[string]any{"wake_at_ms": wake}}})
	if !h.scheduledWaitProtected("s", old, time.UnixMilli(wake).Add(scheduledWaitGrace-time.Millisecond)) || h.scheduledWaitProtected("s", old, time.UnixMilli(wake).Add(scheduledWaitGrace)) {
		t.Fatal("grace boundary incorrect")
	}
	h.mu.Lock()
	h.pendingSessions["s"].activityTimers["timer"] = time.Now().Add(-time.Second).UnixMilli()
	h.mu.Unlock()
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "continued"}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "generating" {
		t.Fatalf("expired timer obscured new activity: %s", got)
	}
	h.SetPendingUser("r", "s", "", "", "", "", "", "", "", false, "second")
	h.BroadcastSessionStream("r", "s", &StreamEvent{executionID: old, Type: "tool_call", Data: agenttypes.ToolCall{CallID: "stale", Status: "running", Meta: map[string]any{"wake_at_ms": wake}}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "waiting" {
		t.Fatalf("old execution changed activity: %s", got)
	}
}

func TestActivityPayloadLiveReplayAndReplying(t *testing.T) {
	handler, hub := newReplyingWaitTestHandler(t)
	connCh := make(chan *websocket.Conn, 1)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		connCh <- conn
		<-done
		conn.Close()
	}))
	defer server.Close()
	defer close(done)
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn := <-connCh
	hub.RegisterClient("client", conn)
	hub.BindSessionClient("s", "client")
	hub.SetPendingUser("r", "s", "", "claude", "", "", "", "", "", false, "x")
	execution := hub.currentExecution("s")
	_, epoch := hub.CompletionHead()
	wake := time.Now().Add(time.Hour).UnixMilli()
	hub.BroadcastSessionStream("r", "s", &StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{CallID: "timer", Status: "running", Meta: map[string]any{"wake_at_ms": wake}}})
	read := func() map[string]any {
		t.Helper()
		var frame map[string]any
		if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := client.ReadJSON(&frame); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	check := func(frame map[string]any) {
		t.Helper()
		payload, ok := frame["payload"].(map[string]any)
		if !ok {
			t.Fatalf("payload %#v", frame)
		}
		a, ok := payload["activity"].(map[string]any)
		if !ok || a["kind"] != "scheduled_wait" || a["wake_at_ms"] != float64(wake) || payload["execution_id"] != execution || payload["epoch"] != epoch {
			t.Fatalf("payload = %#v", payload)
		}
	}
	live := read()
	if live["type"] != "session.stream" {
		t.Fatalf("live = %#v", live)
	}
	check(live)
	hub.ReplayPending("r", "client", "s")
	var replay map[string]any
	for i := 0; i < 2; i++ {
		frame := read()
		if frame["type"] == "session.stream" {
			replay = frame
			break
		}
	}
	if replay == nil {
		t.Fatal("no replay stream")
	}
	check(replay)
	if replay["payload"].(map[string]any)["reset"] != true {
		t.Fatalf("missing reset: %#v", replay)
	}
	w := httptest.NewRecorder()
	handler.handleReplyingSessions(w, httptest.NewRequest(http.MethodGet, "/api/replying-sessions", nil))
	var body struct {
		Sessions []struct {
			Activity    SessionActivity `json:"activity"`
			ExecutionID string          `json:"execution_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 1 || body.Sessions[0].Activity.WakeAtMS != wake || body.Sessions[0].Activity.Kind != "scheduled_wait" || body.Sessions[0].ExecutionID != execution {
		t.Fatalf("replying = %s", w.Body.String())
	}
}

func TestActivityCommonAgentEvents(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "acp"} {
		t.Run(agent, func(t *testing.T) {
			hub := NewStreamHub()
			hub.SetPendingUser("r", "s", "", agent, "", "", "", "", "", false, "x")
			cases := []struct {
				event StreamEvent
				want  string
			}{
				{StreamEvent{Type: "thought_chunk", Data: agenttypes.ThoughtChunk{Content: "reason"}}, "thinking"},
				{StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{CallID: "read", Status: "running", Kind: agenttypes.ToolKindRead}}, "tool"},
				{StreamEvent{Type: "tool_call_update", Data: agenttypes.ToolCall{CallID: "read", Status: "complete"}}, "waiting"},
				{StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "reply"}}, "generating"},
				{StreamEvent{Type: "message_done", Data: agenttypes.MessageDone{}}, "waiting"},
			}
			for _, tc := range cases {
				hub.AppendStreamEvent("r", "s", tc.event)
				if got := hub.ListReplyingSessions()[0].Activity.Kind; got != tc.want {
					t.Fatalf("%s: got %s want %s", tc.event.Type, got, tc.want)
				}
			}
		})
	}
}

func TestActivityRunningToolsSurviveRootTextAndParallelCompletion(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "codex", "", "", "", "", "", false, "x")
	append := func(kind string, call agenttypes.ToolCall) {
		t.Helper()
		h.AppendStreamEvent("r", "s", StreamEvent{Type: kind, Data: call})
	}
	append("tool_call", agenttypes.ToolCall{CallID: "one", Status: "running"})
	append("tool_call", agenttypes.ToolCall{CallID: "two", Status: "running"})
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "message_chunk", Data: agenttypes.MessageChunk{Content: "partial"}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "tool" {
		t.Fatalf("text hid running tools: %q", got)
	}
	append("tool_call_update", agenttypes.ToolCall{CallID: "one", Status: "complete"})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "tool" {
		t.Fatalf("one completion hid parallel tool: %q", got)
	}
	append("tool_call_update", agenttypes.ToolCall{CallID: "two", Status: "failed"})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "waiting" {
		t.Fatalf("all tools completed: %q", got)
	}
}

func TestActivityCorrectionIsolationAndSubagentTools(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "codex", "", "", "", "", "", false, "x")
	append := func(kind string, call agenttypes.ToolCall) {
		t.Helper()
		h.AppendStreamEvent("r", "s", StreamEvent{Type: kind, Data: call})
	}
	append("tool_call", agenttypes.ToolCall{CallID: "agent", Status: "running", RawType: "collabToolCall", Meta: map[string]any{"rawType": "collabToolCall", "tool": "spawnAgent", "receiverThreadIds": []string{"child"}}})
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "tool_call_update", Data: agenttypes.ToolCall{CallID: "agent", Status: "running"}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "subagent" {
		t.Fatalf("collab spawn activity: %q", got)
	}
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "message_correction", Data: agenttypes.MessageCorrection{ParentToolUseID: "agent", Content: "child revised"}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "subagent" {
		t.Fatalf("child correction changed root: %q", got)
	}
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "message_correction", Data: agenttypes.MessageCorrection{Content: "root revised"}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "subagent" {
		t.Fatalf("root correction hid active subagent: %q", got)
	}
	append("tool_call_update", agenttypes.ToolCall{CallID: "agent", Status: "complete"})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "waiting" {
		t.Fatalf("subagent completion: %q", got)
	}

	h.SetPendingUser("r", "s", "", "claude", "", "", "", "", "", false, "next")
	append("tool_call", agenttypes.ToolCall{CallID: "task", Status: "in_progress", Meta: map[string]any{"subagentType": "Explore"}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "subagent" {
		t.Fatalf("claude Task activity: %q", got)
	}
}

func TestActivityTerminalToolCannotBeRevivedByLateRunningUpdate(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "codex", "", "", "", "", "", false, "x")
	call := func(kind, status string) {
		t.Helper()
		h.AppendStreamEvent("r", "s", StreamEvent{Type: kind, Data: agenttypes.ToolCall{CallID: "same-id", Status: status}})
	}
	call("tool_call", "running")
	call("tool_call_update", "complete")
	call("tool_call_update", "running")
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "waiting" {
		t.Fatalf("late running revived terminal tool: %q", got)
	}
}

func TestActivityTaskListToolIsNotMistakenForSubagentEvent(t *testing.T) {
	h := NewStreamHub()
	h.SetPendingUser("r", "s", "", "claude", "", "", "", "", "", false, "x")
	h.AppendStreamEvent("r", "s", StreamEvent{Type: "tool_call", Data: agenttypes.ToolCall{
		CallID: "task-update", Status: "running", Kind: agenttypes.ToolKindTask,
		Meta: map[string]any{"taskId": "7", "taskTool": "TaskUpdate"},
	}})
	if got := h.ListReplyingSessions()[0].Activity.Kind; got != "tool" {
		t.Fatalf("root TaskUpdate misclassified: %q", got)
	}
}
