package acp

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"mindfs/server/internal/agent/types"
)

func TestAGYInitializeVersionIndependent(t *testing.T) {
	for _, version := range []string{"1.6.6", "99.0.0"} {
		t.Run(version, func(t *testing.T) {
			s, wire := newAGYFixture(t)
			s.proc.agyJoin = false
			done := make(chan error, 1)
			go func() { done <- s.proc.Initialize(t.Context()) }()
			id := wire.next(t, "initialize")
			fmt.Fprintf(wire.resp, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":1,"agentCapabilities":{},"agentInfo":{"name":"Antigravity ACP Server","version":%q}}}`+"\n", id, version)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if !s.proc.agyJoin {
				t.Fatal("version blocked AGY")
			}
			result, first := wire.start(t, s)
			follow := agyAppend(t, s, "follow up")
			second := wire.next(t, "session/prompt")
			wire.end(first)
			wire.end(second)
			if <-follow != types.SteerReceiptSent || <-result != nil {
				t.Fatal("handoff failed")
			}
		})
	}
}

func TestAGYFollowupRejectionAndFallback(t *testing.T) {
	cases := []struct {
		name     string
		code     int
		message  string
		receipt  types.SteerReceipt
		disabled bool
	}{
		{"method missing", -32601, "Method not found", types.SteerReceiptRejected, true},
		{"unsupported", -32603, "Concurrent prompts are not supported", types.SteerReceiptRejected, true},
		{"busy", -32603, "session is busy", types.SteerReceiptRejected, false},
		{"permission", -32603, "Can't add this prompt to session native: the running prompt is waiting for a permission or question answer; answer it first", types.SteerReceiptRejected, false},
		{"unknown", -32603, "unexpected internal error", types.SteerReceiptUnknown, false},
		{"ambiguous busy", -32603, "request accepted but session is busy", types.SteerReceiptUnknown, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wire := newAGYFixture(t)
			original, first := wire.start(t, s)
			_, stale := s.ChatSteerTarget()
			follow := agyAppend(t, s, "follow up")
			second := wire.next(t, "session/prompt")
			fmt.Fprintf(wire.resp, `{"jsonrpc":"2.0","id":%d,"error":{"code":%d,"message":%q}}`+"\n", second, tc.code, tc.message)
			if got := <-follow; got != tc.receipt {
				t.Fatalf("receipt %v", got)
			}
			if s.proc.agySteerDisabled.Load() != tc.disabled {
				t.Fatal("wrong fallback state")
			}
			if tc.disabled {
				if id, _ := s.ChatSteerTarget(); id != "" {
					t.Fatal("disabled ticket")
				}
				if got, _ := stale(t.Context(), "stale"); got != types.SteerReceiptRejected {
					t.Fatal("stale ticket accepted")
				}
			} else if tc.receipt == types.SteerReceiptRejected {
				if id, _ := s.ChatSteerTarget(); id == "" {
					t.Fatal("temporary failure disabled steer")
				}
			}
			select {
			case err := <-original:
				t.Fatalf("original ended early: %v", err)
			default:
			}
			wire.chunk("timer fired")
			wire.end(first)
			if err := <-original; tc.receipt == types.SteerReceiptUnknown {
				if !errors.Is(err, types.ErrJoinedTurnInterrupted) {
					t.Fatalf("unknown turn result: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.disabled {
				result := make(chan error, 1)
				go func() { result <- s.SendMessage(types.WithPromptTurnID(t.Context(), "next"), "new") }()
				id := wire.next(t, "session/prompt")
				if err := s.CancelCurrentTurn(); err != nil {
					t.Fatal(err)
				}
				wire.next(t, "session/cancel")
				wire.end(id)
				if err := <-result; err != context.Canceled {
					t.Fatalf("cancel: %v", err)
				}
			}
		})
	}
}

func TestAGYDisabledBeforeWireWrite(t *testing.T) {
	state := &agyState{}
	turn := &agyTurn{id: "id", ctx: t.Context(), ready: true, native: 1}
	state.turn = turn
	p := &Process{}
	w := &agyWrite{state: state, turn: turn, ctx: t.Context()}
	p.agySteerDisabled.Store(true)
	if w.begin(p) {
		t.Fatal("follow up started after disable")
	}
	w.initial = true
	if !w.begin(p) {
		t.Fatal("initial prompt blocked")
	}
	cancel := &agyWrite{state: state, turn: turn, ctx: t.Context(), cancel: true}
	if !cancel.begin(p) {
		t.Fatal("cancel blocked")
	}
}

func TestAGYRejectedWaitsForQueueSettlement(t *testing.T) {
	s, wire := newAGYFixture(t)
	original, first := wire.start(t, s)
	_, send := s.ChatSteerTarget()
	settled := make(chan struct{})
	result := make(chan types.SteerReceipt, 1)
	go func() { receipt, _ := send(types.WithSteerSettled(t.Context(), settled), "queued"); result <- receipt }()
	follow := wire.next(t, "session/prompt")
	wire.end(first)
	fmt.Fprintf(wire.resp, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32601,"message":"Method not found"}}`+"\n", follow)
	if got := <-result; got != types.SteerReceiptRejected {
		t.Fatal(got)
	}
	select {
	case <-original:
		t.Fatal("turn drained before queue settlement")
	default:
	}
	close(settled)
	if err := <-original; err != nil {
		t.Fatal(err)
	}
}
