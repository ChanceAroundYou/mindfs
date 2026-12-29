package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
	"mindfs/server/internal/agent/types"
)

type agyTestIO struct {
	frames chan []byte
	resp   *io.PipeWriter
}

func (w *agyTestIO) Write(b []byte) (int, error) {
	w.frames <- append([]byte(nil), b...)
	return len(b), nil
}

func newAGYFixture(t *testing.T) (*session, *agyTestIO) {
	t.Helper()
	r, w := io.Pipe()
	wire := &agyTestIO{make(chan []byte, 16), w}
	t.Cleanup(func() { _ = w.Close(); _ = r.Close() })
	st := &sessionState{ID: "native"}
	p := &Process{agentName: "antigravity", sessions: map[string]*sessionState{"test": st}, sessionsByID: map[string]*sessionState{"native": st}, agyJoin: true}
	p.conn = sdk.NewClientSideConnection(&mindfsClient{proc: p}, agyWriter{p, wire}, r)
	return &session{sessionKey: "test", proc: p, agentName: p.agentName}, wire
}

func (w *agyTestIO) next(t *testing.T, method string) int {
	t.Helper()
	select {
	case b := <-w.frames:
		var m struct {
			ID     int
			Method string
		}
		if json.Unmarshal(b, &m) != nil || m.Method != method {
			t.Fatalf("%s: %s", method, b)
		}
		return m.ID
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout waiting for %s", method)
	}
	return 0
}

func (w *agyTestIO) end(id int) {
	fmt.Fprintf(w.resp, "{\"id\":%d,\"jsonrpc\":\"2.0\",\"result\":{\"stopReason\":\"end_turn\"}}\n", id)
}
func (w *agyTestIO) chunk(text string) {
	fmt.Fprintf(w.resp, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"native","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}}`+"\n", text)
}
func (w *agyTestIO) start(t *testing.T, s *session) (<-chan error, int) {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- s.SendMessage(types.WithPromptTurnID(t.Context(), "user-id"), "USER_A") }()
	id := w.next(t, "session/prompt")
	deadline := time.Now().Add(time.Second)
	for {
		if target, _ := s.ChatSteerTarget(); target != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initial prompt not ready")
		}
		time.Sleep(time.Millisecond)
	}
	return result, id
}

func agyAppend(t *testing.T, s *session, body string) <-chan types.SteerReceipt {
	t.Helper()
	id, send := s.ChatSteerTarget()
	if id != "user-id" || send == nil {
		t.Fatal("missing native target")
	}
	out := make(chan types.SteerReceipt, 1)
	go func() { r, _ := send(t.Context(), body); out <- r }()
	return out
}

func TestAGYJoinDrainsNotificationsOnce(t *testing.T) {
	s, wire := newAGYFixture(t)
	var mu sync.Mutex
	var got []string
	s.OnUpdate(func(ev types.Event) {
		mu.Lock()
		defer mu.Unlock()
		if m, ok := ev.Data.(types.MessageChunk); ok {
			got = append(got, m.Content)
		}
		if ev.Type == types.EventTypeMessageDone {
			got = append(got, "done")
		}
	})
	result, a := wire.start(t, s)
	wire.chunk("head")
	_, stale := s.ChatSteerTarget()
	bResult := agyAppend(t, s, "USER_B")
	b := wire.next(t, "session/prompt")
	wire.end(a)
	wire.chunk("tail")
	cResult := agyAppend(t, s, "USER_C")
	c := wire.next(t, "session/prompt")
	wire.end(b)
	if <-bResult != types.SteerReceiptSent {
		t.Fatal("second prompt failed")
	}
	select {
	case <-result:
		t.Fatal("early finish")
	default:
	}
	wire.chunk("reply")
	wire.end(c)
	if <-cResult != types.SteerReceiptSent || <-result != nil {
		t.Fatal("final prompt failed")
	}
	mu.Lock()
	if strings.Join(got, ",") != "head,tail,reply,done" {
		t.Fatalf("updates: %v", got)
	}
	mu.Unlock()
	result, a = wire.start(t, s)
	if r, _ := stale(t.Context(), "old"); r != types.SteerReceiptRejected {
		t.Fatal("stale steer")
	}
	wire.end(a)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestAGYJoinPermissionAndLateRejection(t *testing.T) {
	s, wire := newAGYFixture(t)
	result, a := wire.start(t, s)
	_, send := s.ChatSteerTarget()
	st := s.proc.getSessionByKey("test")
	st.agy.permission(true)
	if id, _ := s.ChatSteerTarget(); id != "" {
		t.Fatal("pending permission got ticket")
	}
	if receipt, _ := send(t.Context(), "unsafe"); receipt != types.SteerReceiptRejected {
		t.Fatal(receipt)
	}
	st.agy.permission(false)
	bResult := agyAppend(t, s, "follow up")
	b := wire.next(t, "session/prompt")
	fmt.Fprintf(wire.resp, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32603,"message":"Can't add this prompt to session native: the running prompt is waiting for a permission or question answer; answer it or send session/cancel, then send this prompt again"}}`+"\n", b)
	if <-bResult != types.SteerReceiptRejected {
		t.Fatal("explicit rejection")
	}
	wire.end(a)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestAGYJoinCancelAndDisconnect(t *testing.T) {
	s, wire := newAGYFixture(t)
	result, a := wire.start(t, s)
	bResult := agyAppend(t, s, "follow up")
	wire.next(t, "session/prompt")
	wire.end(a)
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatal(err)
	}
	wire.next(t, "session/cancel")
	if id, _ := s.ChatSteerTarget(); id != "" {
		t.Fatal("cancelled target")
	}
	_ = wire.resp.Close()
	if <-bResult != types.SteerReceiptUnknown {
		t.Fatal("disconnect must not resend")
	}
	if <-result == nil {
		t.Fatal("disconnect reported success")
	}
}

func TestAGYJoinedNativeCancellation(t *testing.T) {
	s, wire := newAGYFixture(t)
	result, a := wire.start(t, s)
	bResult := agyAppend(t, s, "cancel me")
	b := wire.next(t, "session/prompt")
	wire.end(a)
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatal(err)
	}
	wire.next(t, "session/cancel")
	fmt.Fprintf(wire.resp, `{"jsonrpc":"2.0","id":%d,"result":{"stopReason":"cancelled"}}`+"\n", b)
	if <-bResult != types.SteerReceiptUnknown {
		t.Fatal("ambiguous receipt")
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel became success: %v", err)
	}
}

func TestAGYJoinDrainsCallbacksOnDisconnect(t *testing.T) {
	s, wire := newAGYFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	s.OnUpdate(func(ev types.Event) { close(entered); <-release })
	result, _ := wire.start(t, s)
	st := s.proc.getSessionByKey("test")
	update := st.getOnUpdate()
	event := wrapSessionUpdate("native", sdk.SessionUpdate{AgentMessageChunk: &sdk.SessionUpdateAgentMessageChunk{Content: sdk.TextBlock("late")}})
	go update(event)
	<-entered
	_ = wire.resp.Close()
	select {
	case <-result:
		close(release)
		t.Fatal("returned with running callback")
	case <-time.After(80 * time.Millisecond):
	}
	close(release)
	if err := <-result; err == nil {
		t.Fatal("disconnect became success")
	}
	update(event)
}

type agyShortPipe struct{ writes int }

func (p *agyShortPipe) Write(frame []byte) (int, error) { p.writes++; return len(frame) - 1, nil }

func TestAGYWriterRejectsStaleAndShortFrames(t *testing.T) {
	state := &agyState{}
	p := &Process{}
	turn := &agyTurn{id: "old", ctx: t.Context(), ready: true, native: 1}
	state.turn = turn
	out := &agyShortPipe{}
	writer := agyWriter{p, out}
	for _, mode := range []string{"short", "permission", "cancelled", "withdraw", "expired", "staleCancel"} {
		ctx, cancel := context.WithCancel(t.Context())
		state.turn = turn
		turn.native = 1
		state.permissions = 0
		w := &agyWrite{state: state, turn: turn, ctx: ctx, written: make(chan struct{})}
		method := "session/prompt"
		switch mode {
		case "permission":
			state.permissions = 1
		case "cancelled":
			cancel()
		case "withdraw":
			if !w.withdraw() {
				t.Fatal("withdraw not honored")
			}
		case "expired":
			turn.native = 0
		case "staleCancel":
			w.cancel = true
			method = "session/cancel"
			state.turn = &agyTurn{}
		}
		meta, release := p.trackAGYWrite(w)
		frame, err := json.Marshal(map[string]any{"method": method, "params": map[string]any{"_meta": meta}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = writer.Write(frame)
		release()
		cancel()
		if mode == "short" && !errors.Is(err, io.ErrShortWrite) || mode != "short" && !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: %v", mode, err)
		}
		select {
		case <-w.written:
			t.Fatalf("accepted %s", mode)
		default:
		}
	}
	if out.writes != 1 {
		t.Fatalf("stale request reached pipe: %d", out.writes)
	}
}

func TestAGYSessionScopedCancellation(t *testing.T) {
	s, wire := newAGYFixture(t)
	other := &session{sessionKey: "another", proc: s.proc, agentName: s.agentName}
	st := &sessionState{ID: "other-native"}
	s.proc.sessions[other.sessionKey] = st
	s.proc.sessionsByID[string(st.ID)] = st
	first, a := wire.start(t, s)
	second, b := wire.start(t, other)
	if err := s.CancelCurrentTurn(); err != nil {
		t.Fatal(err)
	}
	wire.next(t, "session/cancel")
	wire.end(a)
	if !errors.Is(<-first, context.Canceled) {
		t.Fatal("wrong cancellation")
	}
	add := agyAppend(t, other, "other")
	c := wire.next(t, "session/prompt")
	wire.end(b)
	wire.end(c)
	if <-add != types.SteerReceiptSent || <-second != nil {
		t.Fatal("cancel leaked to sibling")
	}
}

func TestAGYSubmissionOutlivesTicket(t *testing.T) {
	s, wire := newAGYFixture(t)
	result, a := wire.start(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, send := s.ChatSteerTarget()
	submitted := make(chan struct{})
	receipt := make(chan types.SteerReceipt, 1)
	go func() { r, _ := send(types.WithSteerSubmitted(ctx, func() { close(submitted) }), "B"); receipt <- r }()
	b := wire.next(t, "session/prompt")
	<-submitted
	cancel()
	wire.end(a)
	wire.end(b)
	if <-receipt != types.SteerReceiptSent || <-result != nil {
		t.Fatal("write ticket cancelled live timer")
	}
}
