package acp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"sync/atomic"
	"time"
)

// The SDK serializes one whole JSON-RPC frame per Write, but does not check
// cancellation after taking its write lock. Revalidate the exact turn here.
const agyWriteKey = "mindfs/prompt"

type agyWriter struct {
	p   *Process
	out io.Writer
}

type agyWrite struct {
	state           *agyState
	turn            *agyTurn
	ctx             context.Context
	cancel, initial bool
	withdrawn       bool
	started         atomic.Bool
	written         chan struct{}
}

func (p *Process) trackAGYWrite(w *agyWrite) (map[string]any, func()) {
	id := rand.Text()
	p.agyWrites.Store(id, w)
	return map[string]any{agyWriteKey: id}, func() { p.agyWrites.Delete(id) }
}

func (w *agyWrite) withdraw() bool {
	w.state.mu.Lock()
	defer w.state.mu.Unlock()
	w.withdrawn = true
	return !w.started.Load()
}

func (w *agyWrite) begin(p *Process) bool {
	s := w.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn != w.turn || w.withdrawn || w.ctx.Err() != nil || w.started.Load() {
		return false
	}
	if !w.cancel && (w.turn.stopped || (!w.initial && (p.agySteerDisabled.Load() || !s.eligible(w.turn) || w.turn.native == 0))) {
		return false
	}
	if !w.cancel {
		w.turn.native++
	}
	w.started.Store(true)
	return true
}

func (out agyWriter) Write(b []byte) (int, error) {
	if !bytes.Contains(b, []byte(agyWriteKey)) {
		return out.out.Write(b)
	}
	var frame struct {
		Method string `json:"method"`
		Params struct {
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if err := json.Unmarshal(b, &frame); err != nil {
		return 0, err
	}
	id, _ := frame.Params.Meta[agyWriteKey].(string)
	if id == "" || (frame.Method != "session/prompt" && frame.Method != "session/cancel") {
		return out.out.Write(b)
	}
	value, ok := out.p.agyWrites.Load(id)
	if !ok {
		return 0, context.Canceled
	}
	w := value.(*agyWrite)
	if !w.begin(out.p) {
		return 0, context.Canceled
	}
	if f, ok := out.out.(interface{ SetWriteDeadline(time.Time) error }); ok {
		until := time.Now().Add(10 * time.Second)
		if d, has := w.ctx.Deadline(); has && d.Before(until) {
			until = d
		}
		if f.SetWriteDeadline(until) == nil {
			defer f.SetWriteDeadline(time.Time{})
		}
	}
	n, err := out.out.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err == nil {
		if w.initial {
			w.state.mu.Lock()
			w.turn.ready = true
			w.state.mu.Unlock()
		}
		if w.written != nil {
			close(w.written)
		}
	}
	return n, err
}
