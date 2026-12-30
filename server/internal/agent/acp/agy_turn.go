package acp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	sdk "github.com/coder/acp-go-sdk"
	"mindfs/server/internal/agent/types"
)

// AGY may end the previous prompt immediately after accepting another one,
// while still producing the previous answer and running its timers. Only the
// owner of the first prompt may finish MindFS's turn.
type agyState struct {
	mu          sync.Mutex
	events      sync.Mutex
	turn        *agyTurn
	permissions int
}

type agyTurn struct {
	id                        string
	ctx                       context.Context
	ready, stopped, cancelled bool
	native                    int
	pending                   int
	drained                   chan struct{}
	err                       error
	response                  sdk.PromptResponse
	next, last                int
}

func (s *agyState) permission(start bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if start {
		s.permissions++
	} else {
		s.permissions--
	}
}

func (s *agyState) eligible(t *agyTurn) bool {
	return t != nil && t == s.turn && t.id != "" && t.ready && !t.stopped && t.ctx.Err() == nil && s.permissions == 0
}

func (s *agyState) finish(t *agyTurn, w *agyWrite, n int, resp sdk.PromptResponse, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.started.Load() {
		t.native--
	}
	if t.cancelled || resp.StopReason == sdk.StopReasonCancelled || errors.Is(t.ctx.Err(), context.Canceled) {
		err = context.Canceled
	} else if err != nil && t.next != 0 {
		err = types.ErrJoinedTurnInterrupted
	}
	if err != nil && t.err == nil {
		t.err = err
		t.stopped = true
	}
	if n >= t.last {
		t.last = n
		t.response = resp
	}
	t.pending--
	if t.pending == 0 {
		s.turn = nil
		close(t.drained)
	}
}

// Capture the original listener. An SDK permission callback may run outside
// its notification queue, even after Prompt has returned on a disconnect.
func (state *sessionState) bindAGYHandler(t *agyTurn, handler func(SessionUpdate)) {
	s := &state.agy
	state.mu.Lock()
	defer state.mu.Unlock()
	state.agyHandler = func(event SessionUpdate) {
		s.events.Lock()
		defer s.events.Unlock()
		s.mu.Lock()
		current := s.turn == t
		s.mu.Unlock()
		if current && handler != nil {
			handler(event)
		}
	}
}

func (p *Process) joinedPrompt(ctx context.Context, state *sessionState, req sdk.PromptRequest, handler func(SessionUpdate)) (sdk.PromptResponse, error) {
	s := &state.agy
	t := &agyTurn{id: types.PromptTurnIDFromContext(ctx), ctx: ctx, pending: 1, drained: make(chan struct{})}
	s.mu.Lock()
	if s.turn != nil {
		s.mu.Unlock()
		return sdk.PromptResponse{}, errors.New("AGY turn already active")
	}
	s.turn = t
	s.mu.Unlock()
	state.bindAGYHandler(t, handler)
	write := &agyWrite{ctx: ctx, state: s, turn: t, initial: true}
	meta, release := p.trackAGYWrite(write)
	req.Meta = meta
	resp, err := p.conn.Prompt(ctx, req)
	release()
	s.finish(t, write, 0, resp, err)
	<-t.drained
	s.events.Lock()
	s.events.Unlock()
	// Prompt identity belongs to the first user message. Only the context
	// snapshot is taken from the last request, never its user message ID.
	if t.response.Usage != nil {
		resp.Usage = t.response.Usage
	}
	return resp, t.err
}

func (s *session) ChatSteerTarget() (string, func(context.Context, string) (types.SteerReceipt, error)) {
	if s == nil || s.proc == nil || !s.proc.agyJoin || s.proc.agySteerDisabled.Load() || s.agentName != "antigravity" {
		return "", nil
	}
	p := s.proc
	state := p.getSessionByKey(s.sessionKey)
	if state == nil || state.getWorkerLease() != nil {
		return "", nil
	}
	a := &state.agy
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.turn
	if !a.eligible(t) {
		return "", nil
	}
	used := false
	return t.id, func(ctx context.Context, text string) (types.SteerReceipt, error) {
		if ctx.Err() != nil || strings.TrimSpace(text) == "" || p.getSessionByKey(s.sessionKey) != state {
			return types.SteerReceiptRejected, nil
		}
		a.mu.Lock()
		if used || p.agySteerDisabled.Load() || !a.eligible(t) {
			a.mu.Unlock()
			return types.SteerReceiptRejected, nil
		}
		used = true
		t.pending++
		t.next++
		n := t.next
		a.mu.Unlock()
		return p.continueAGY(ctx, state, t, n, text)
	}
}

func agyPermissionRefusal(err error, id sdk.SessionId) bool {
	var rpc *sdk.RequestError
	return errors.As(err, &rpc) && rpc.Code == -32603 && strings.HasPrefix(rpc.Message,
		"Can't add this prompt to session "+string(id)+": the running prompt is waiting for a permission or question answer;")
}

func agyBusyRefusal(err error) bool {
	var rpc *sdk.RequestError
	if !errors.As(err, &rpc) {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(rpc.Message))
	for _, phrase := range []string{"session is busy", "session busy", "prompt already in progress", "prompt is already in progress"} {
		if msg == phrase {
			return true
		}
	}
	return false
}

// Only explicit protocol or concurrent-prompt incompatibility proves that the
// request was not consumed. Busy, permission and unrecognized failures do not.
func agyUnsupported(err error) bool {
	var rpc *sdk.RequestError
	if !errors.As(err, &rpc) {
		return false
	}
	if rpc.Code == -32601 {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(rpc.Message))
	for _, phrase := range []string{
		"concurrent prompts are not supported", "concurrent prompt is not supported",
		"does not support concurrent prompts", "does not support concurrent prompt",
		"concurrent prompts not supported", "concurrent prompt not supported",
	} {
		if msg == phrase {
			return true
		}
	}
	return false
}

func (p *Process) continueAGY(ticket context.Context, state *sessionState, t *agyTurn, n int, text string) (types.SteerReceipt, error) {
	w := &agyWrite{state: &state.agy, turn: t, ctx: ticket, written: make(chan struct{})}
	meta, release := p.trackAGYWrite(w)
	done := make(chan types.SteerReceipt, 1)
	go func() {
		defer release()
		// No inherited MessageId. The queue ID is recorded independently in the
		// original exchange. Its delivery deadline must not cancel a live timer.
		resp, err := p.conn.Prompt(t.ctx, sdk.PromptRequest{SessionId: state.ID, Prompt: []sdk.ContentBlock{sdk.TextBlock(text)}, Meta: meta})
		result := types.SteerReceiptSent
		switch {
		case !w.started.Load() || agyPermissionRefusal(err, state.ID) || agyBusyRefusal(err) || agyUnsupported(err):
			if w.started.Load() && agyUnsupported(err) {
				p.agySteerDisabled.Store(true)
			}
			result = types.SteerReceiptRejected
			n = -1
			resp = sdk.PromptResponse{}
			err = nil
		case err != nil || resp.StopReason == sdk.StopReasonCancelled:
			result = types.SteerReceiptUnknown
			// The delivery is unknown; preserve the interrupted-turn contract
			// while waiting for the original prompt and its notifications.
			n = -1
			if !errors.Is(t.ctx.Err(), context.Canceled) && resp.StopReason != sdk.StopReasonCancelled {
				err = types.ErrJoinedTurnInterrupted
			}
		}
		if result == types.SteerReceiptRejected {
			// Let the queue restore the rejected item before the original turn
			// drains; otherwise the next turn can miss that item.
			done <- result
			if settled := types.SteerSettled(ticket); settled != nil {
				timer := time.NewTimer(2 * time.Second)
				select {
				case <-settled:
				case <-t.ctx.Done():
				case <-timer.C:
				}
				timer.Stop()
			}
			state.agy.finish(t, w, n, resp, err)
			return
		}
		state.agy.finish(t, w, n, resp, err)
		done <- result
	}()
	select {
	case receipt := <-done:
		return receipt, nil
	case <-w.written:
		// Free the queue head after the bytes are handed off. The caller keeps
		// an independent read-only notice until the native result is known.
		types.NotifySteerSubmitted(ticket)
		return <-done, nil
	case <-ticket.Done():
		if w.withdraw() {
			return types.SteerReceiptRejected, nil
		}
		return types.SteerReceiptUnknown, ticket.Err()
	}
}

func (p *Process) cancelAGYPrompt(state *sessionState, t *agyTurn) error {
	a := &state.agy
	a.mu.Lock()
	if t == nil || t != a.turn || t.cancelled {
		a.mu.Unlock()
		return nil
	}
	t.stopped, t.cancelled = true, true
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	meta, release := p.trackAGYWrite(&agyWrite{state: a, turn: t, ctx: ctx, cancel: true})
	done := make(chan error, 1)
	go func() {
		defer release()
		done <- p.conn.Cancel(ctx, sdk.CancelNotification{SessionId: state.ID, Meta: meta})
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
