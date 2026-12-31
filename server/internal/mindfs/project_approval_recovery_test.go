package mindfs

import (
	"context"
	"testing"
	"time"
)

func TestProjectApprovalRecoveryPreflight(t *testing.T) {
	ctx := context.Background()
	fx, life, card := newResumeFixture(t)
	approved, err := life.DecideTaskApproval(ctx, card.ID, PendingAskDecisionInput{Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: card.UserID})
	if err != nil {
		t.Fatal(err)
	}
	if err = fx.svc.ValidateApprovedProjectAction(ctx, approved, card.UserID); err != nil {
		t.Fatalf("valid original: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*PendingAsk)
	}{
		{"user", func(a *PendingAsk) { a.UserID = "other" }},
		{"expiry", func(a *PendingAsk) { v := time.Now().Add(-time.Second); a.ExpiresAt = &v }},
		{"status", func(a *PendingAsk) { a.Status = PendingAskStatusExecutionUnknown }},
		{"generic", func(a *PendingAsk) { a.ActionKind = "session.delete" }},
		{"binding", func(a *PendingAsk) { a.DecisionID = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := approved
			tc.mutate(&a)
			if err := fx.svc.ValidateApprovedProjectAction(ctx, a, card.UserID); err == nil {
				t.Fatal("accepted invalid card")
			}
		})
	}
	after, err := life.GetTaskApproval(ctx, card.ID)
	if err != nil || after.Status != PendingAskStatusApproved {
		t.Fatalf("card changed: %+v %v", after, err)
	}
	claimed, err := life.ClaimTaskApprovalExecution(ctx, card.ID, card.UserID, "recovery", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.ValidateApprovedProjectAction(ctx, approved, card.UserID); err == nil {
		t.Fatal("stale approved input accepted after persistent claim")
	}
	result, err := fx.svc.ResumeApprovedProjectAction(ctx, claimed)
	if err != nil || !result.Started {
		t.Fatalf("resume: %+v %v", result, err)
	}
}
