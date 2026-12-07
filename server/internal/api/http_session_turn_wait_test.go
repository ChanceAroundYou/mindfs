package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/controlsync"
)

// withTurnWaitTimers swaps the package-level slice timers for the duration of a
// test so the wait slices run in milliseconds instead of seconds.
func withTurnWaitTimers(t *testing.T, min, def, max time.Duration) {
	t.Helper()
	prevMin, prevDef, prevMax := turnWaitMinTimeout, turnWaitDefaultTimeout, turnWaitMaxTimeout
	turnWaitMinTimeout, turnWaitDefaultTimeout, turnWaitMaxTimeout = min, def, max
	t.Cleanup(func() {
		turnWaitMinTimeout, turnWaitDefaultTimeout, turnWaitMaxTimeout = prevMin, prevDef, prevMax
	})
}

func newTurnWaitTestHandler() (*HTTPHandler, *StreamHub, chi.Router) {
	app := &AppContext{}
	hub := app.GetSessionStreamHub()
	h := &HTTPHandler{AppContext: app}
	router := chi.NewRouter()
	router.Get("/api/sessions/{key}/turns/{request_id}/wait", h.handleSessionTurnWait)
	return h, hub, router
}

func getTurnWait(router http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestTurnWaitClampsSliceTo20SecondsAndReturnsRunning(t *testing.T) {
	withTurnWaitTimers(t, 1*time.Millisecond, 30*time.Millisecond, 30*time.Millisecond)
	_, hub, router := newTurnWaitTestHandler()

	hub.RegisterTurn("root", "sess", "req-1", false)

	// A request asking for 120s must be clamped to the slice ceiling, not honored.
	if got := resolveTurnWaitTimeout("120s"); got != turnWaitMaxTimeout {
		t.Fatalf("resolveTurnWaitTimeout(120s) = %v, want clamp to %v", got, turnWaitMaxTimeout)
	}

	start := time.Now()
	rec := getTurnWait(router, "/api/sessions/sess/turns/req-1/wait?root=root&timeout=120s")
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if elapsed > time.Second {
		t.Fatalf("slice took %v, expected it clamped to the millisecond ceiling", elapsed)
	}
	var body struct {
		Status TurnWaitStatus `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Status != TurnWaitRunning {
		t.Fatalf("status = %q, want running", body.Status)
	}
}

func TestTurnWaitReturnsReplyTextImmediatelyOnCompletion(t *testing.T) {
	withTurnWaitTimers(t, 1*time.Millisecond, 2*time.Second, 2*time.Second)
	_, hub, router := newTurnWaitTestHandler()

	hub.RegisterTurn("root", "sess", "req-2", false)
	go func() {
		time.Sleep(20 * time.Millisecond)
		hub.FinishTurn("root", "sess", "req-2", TurnWaitOutcome{
			Status:      TurnWaitCompleted,
			ReplyText:   "the answer",
			ExchangeSeq: 18,
		})
	}()

	rec := getTurnWait(router, "/api/sessions/sess/turns/req-2/wait?root=root&timeout=2s")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body TurnWaitOutcome
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Status != TurnWaitCompleted || body.ReplyText != "the answer" || body.ExchangeSeq != 18 {
		t.Fatalf("outcome = %+v, want completed with reply_text/exchange_seq", body)
	}

	// A late waiter after completion must hit the retained result immediately.
	late := getTurnWait(router, "/api/sessions/sess/turns/req-2/wait?root=root&timeout=2s")
	var lateBody TurnWaitOutcome
	if err := json.Unmarshal(late.Body.Bytes(), &lateBody); err != nil {
		t.Fatalf("decode late: %v", err)
	}
	if late.Code != http.StatusOK || lateBody.Status != TurnWaitCompleted || lateBody.ReplyText != "the answer" {
		t.Fatalf("late waiter = %d %+v, want retained completed", late.Code, lateBody)
	}

	// Unknown request_id must 404 with code turn_not_found.
	missing := getTurnWait(router, "/api/sessions/sess/turns/nope/wait?root=root&timeout=2s")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing status = %d, want 404", missing.Code)
	}
	var errBody map[string]any
	if err := json.Unmarshal(missing.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("decode missing: %v", err)
	}
	if errBody["code"] != "turn_not_found" {
		t.Fatalf("missing code = %v, want turn_not_found", errBody["code"])
	}
}

func TestTurnWaitReturnsAwaitingUserOnAskUser(t *testing.T) {
	withTurnWaitTimers(t, 1*time.Millisecond, 2*time.Second, 2*time.Second)
	_, hub, router := newTurnWaitTestHandler()

	hub.RegisterTurn("root", "sess", "req-3", false)
	go func() {
		time.Sleep(20 * time.Millisecond)
		hub.MarkTurnAwaitingUser("root", "sess", "Which file?")
	}()

	rec := getTurnWait(router, "/api/sessions/sess/turns/req-3/wait?root=root&timeout=2s")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body TurnWaitOutcome
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Status != TurnWaitAwaitingUser || body.QuestionSummary != "Which file?" {
		t.Fatalf("outcome = %+v, want awaiting_user with question_summary", body)
	}
}

// TestBroadcastSessionUpdateWakesTurnOnAskUser drives the appcontext wiring: an
// ask_user stream event must wake any request_id waiting on the session, not
// just the direct hub call.
func TestBroadcastSessionUpdateWakesTurnOnAskUser(t *testing.T) {
	withTurnWaitTimers(t, 1*time.Millisecond, 2*time.Second, 2*time.Second)
	app := &AppContext{}
	hub := app.GetSessionStreamHub()
	hub.RegisterTurn("root", "sess", "req-ask", false)

	go func() {
		time.Sleep(20 * time.Millisecond)
		app.BroadcastSessionUpdate("root", "sess", agenttypes.Event{
			Type: agenttypes.EventTypeToolCall,
			Data: agenttypes.ToolCall{
				CallID: "call-1",
				Kind:   agenttypes.ToolKindAskUser,
				Status: "running",
				Content: []agenttypes.ToolCallContentItem{
					{Text: "Pick a branch"},
				},
			},
		})
	}()

	outcome, ok := hub.WaitTurn(context.Background(), "root", "sess", "req-ask", 2*time.Second)
	if !ok {
		t.Fatal("turn not found after register")
	}
	if outcome.Status != TurnWaitAwaitingUser || outcome.QuestionSummary != "Pick a branch" {
		t.Fatalf("outcome = %+v, want awaiting_user 'Pick a branch'", outcome)
	}
}

// turnWaitRelayHub is a RelayHubService that dials a live httptest server so the
// relay handler proxies real bytes over the borrowed connection.
type turnWaitRelayHub struct {
	addr string
}

func (h turnWaitRelayHub) EdgeByRelayName(_ context.Context, name string) (controlsync.EdgeInfo, error) {
	return controlsync.EdgeInfo{InstanceID: "edge-" + name, RelayName: name}, nil
}

func (h turnWaitRelayHub) Acquire(_ context.Context, _ string) (net.Conn, error) {
	return net.Dial("tcp", h.addr)
}

func (h turnWaitRelayHub) Online(string) bool { return true }

func TestTurnWaitOverRelaySurvivesMultiSliceWait(t *testing.T) {
	withTurnWaitTimers(t, 1*time.Millisecond, 40*time.Millisecond, 40*time.Millisecond)
	_, hub, edgeRouter := newTurnWaitTestHandler()
	hub.RegisterTurn("root", "sess", "req-4", false)

	edgeSrv := httptest.NewServer(edgeRouter)
	defer edgeSrv.Close()
	relay := NewRelayHandler(turnWaitRelayHub{addr: strings.TrimPrefix(edgeSrv.URL, "http://")})

	// First slice: still running, returns before the slice ceiling.
	first := getTurnWait(relay, "/relay/edge1/api/sessions/sess/turns/req-4/wait?root=root&timeout=40ms")
	var firstBody TurnWaitOutcome
	if err := json.Unmarshal(first.Body.Bytes(), &firstBody); err != nil {
		t.Fatalf("decode first: %v", err)
	}
	if first.Code != http.StatusOK || firstBody.Status != TurnWaitRunning {
		t.Fatalf("first slice = %d %+v, want running", first.Code, firstBody)
	}

	// Complete between slices; the second slice over a fresh relay connection
	// must return the result (proves multi-slice wait, no duplicate submission).
	hub.FinishTurn("root", "sess", "req-4", TurnWaitOutcome{
		Status: TurnWaitCompleted, ReplyText: "done over relay", ExchangeSeq: 9,
	})
	second := getTurnWait(relay, "/relay/edge1/api/sessions/sess/turns/req-4/wait?root=root&timeout=40ms")
	var secondBody TurnWaitOutcome
	if err := json.Unmarshal(second.Body.Bytes(), &secondBody); err != nil {
		t.Fatalf("decode second: %v", err)
	}
	if second.Code != http.StatusOK || secondBody.Status != TurnWaitCompleted || secondBody.ReplyText != "done over relay" {
		t.Fatalf("second slice = %d %+v, want completed", second.Code, secondBody)
	}
}

func TestMarkTurnAwaitingUserDoesNotSettleQueuedTurns(t *testing.T) {
	withTurnWaitTimers(t, 1*time.Millisecond, 30*time.Millisecond, 30*time.Millisecond)
	_, hub, _ := newTurnWaitTestHandler()

	hub.RegisterTurn("root", "sess", "req-run", false)
	hub.RegisterTurn("root", "sess", "req-queued", true)

	hub.MarkTurnAwaitingUser("root", "sess", "Proceed?")

	runOut, ok := hub.WaitTurn(context.Background(), "root", "sess", "req-run", 50*time.Millisecond)
	if !ok || runOut.Status != TurnWaitAwaitingUser || runOut.QuestionSummary != "Proceed?" {
		t.Fatalf("running turn = %+v ok=%v, want awaiting_user 'Proceed?'", runOut, ok)
	}
	queuedOut, ok := hub.WaitTurn(context.Background(), "root", "sess", "req-queued", 10*time.Millisecond)
	if !ok || queuedOut.Status != TurnWaitQueued {
		t.Fatalf("queued turn = %+v ok=%v, want still queued (not settled by earlier turn's ask_user)", queuedOut, ok)
	}
	hub.MarkTurnRunning("root", "sess", "req-queued")
	hub.FinishTurn("root", "sess", "req-queued", TurnWaitOutcome{
		Status: TurnWaitCompleted, ReplyText: "queued turn succeeded", ExchangeSeq: 22,
	})
	doneOut, ok := hub.WaitTurn(context.Background(), "root", "sess", "req-queued", 50*time.Millisecond)
	if !ok || doneOut.Status != TurnWaitCompleted || doneOut.ReplyText != "queued turn succeeded" {
		t.Fatalf("queued turn final = %+v ok=%v, want completed", doneOut, ok)
	}
}

func TestTurnWaitRejectsMissingRootOrInvalidTimeout(t *testing.T) {
	_, hub, router := newTurnWaitTestHandler()
	hub.RegisterTurn("root", "sess", "req-1", false)

	missingRoot := getTurnWait(router, "/api/sessions/sess/turns/req-1/wait?timeout=2s")
	if missingRoot.Code != http.StatusBadRequest {
		t.Fatalf("missing root status = %d, want 400 (%s)", missingRoot.Code, missingRoot.Body.String())
	}
	badTimeout := getTurnWait(router, "/api/sessions/sess/turns/req-1/wait?root=root&timeout=notaduration")
	if badTimeout.Code != http.StatusBadRequest {
		t.Fatalf("invalid timeout status = %d, want 400 (%s)", badTimeout.Code, badTimeout.Body.String())
	}
}
