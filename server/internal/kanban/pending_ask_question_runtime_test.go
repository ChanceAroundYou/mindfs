package kanban

import (
	"context"
	"errors"
	"testing"
)

func TestPendingAskQuestionRuntimeLookupReleaseAndClose(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()
	ask, err := store.CreatePendingAsk(ctx, pendingAskNodeQuestionInput())
	if err != nil {
		t.Fatalf("create ask: %v", err)
	}

	got, err := store.GetPendingAskByToolCall(ctx, ask.SessionKey, ask.ToolCallID)
	if err != nil || got.ID != ask.ID {
		t.Fatalf("lookup by tool call = %#v, %v", got, err)
	}
	if _, err := store.GetPendingAskByToolCall(ctx, ask.SessionKey, "missing"); !errors.Is(err, ErrPendingAskNotFound) {
		t.Fatalf("missing lookup err = %v", err)
	}

	claimed, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{
		Answers: PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_0": {Selected: []string{"o_0"}},
		}},
		AnsweredBy: PendingAskActorRouter,
		ClaimToken: "claim-1",
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.ReleaseQuestionAnswerClaim(ctx, ask.ID, "wrong"); !errors.Is(err, ErrPendingAskClaimMismatch) {
		t.Fatalf("wrong release token err = %v", err)
	}
	released, err := store.ReleaseQuestionAnswerClaim(ctx, ask.ID, claimed.AnswerClaimToken)
	if err != nil || released.Status != PendingAskStatusPending || released.AnswerClaimToken != "" {
		t.Fatalf("released = %#v, %v", released, err)
	}

	if _, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{
		Answers: PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_0": {Selected: []string{"o_1"}},
		}},
		AnsweredBy: PendingAskActorUser,
		ClaimToken: "claim-2",
	}); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	ended, err := store.EndNodeQuestionAskForToolCall(ctx, ask.SessionKey, ask.ToolCallID, "tool closed")
	if err != nil || ended != 1 {
		t.Fatalf("end by tool call = %d, %v", ended, err)
	}
	closed, err := store.GetPendingAsk(ctx, ask.ID)
	if err != nil || closed.Status != PendingAskStatusCancelled {
		t.Fatalf("closed ask = %#v, %v", closed, err)
	}
	if ended, err := store.EndOpenNodeQuestionAsksForSession(ctx, ask.SessionKey, "turn ended"); err != nil || ended != 0 {
		t.Fatalf("end empty session = %d, %v", ended, err)
	}

	second, err := store.CreatePendingAsk(ctx, PendingAskCreate{
		TaskID: "task-1", RunflowID: "run-1", NodeID: "node-1",
		Source: PendingAskSourceNode, Kind: PendingAskKindQuestion,
		SessionKey: "sess-node-1", ToolCallID: "call-2",
		Questions: []PendingAskQuestion{{ID: "q_0", Question: "Next?", AllowFreeText: true}},
	})
	if err != nil {
		t.Fatalf("create second ask: %v", err)
	}
	if ended, err := store.EndOpenNodeQuestionAsksForSession(ctx, second.SessionKey, "turn ended"); err != nil || ended != 1 {
		t.Fatalf("end open asks = %d, %v", ended, err)
	}
}
