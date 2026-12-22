package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestPendingAskQuestionOptionValidation(t *testing.T) {
	valid := pendingAskNodeQuestionInput().Questions
	if err := ValidatePendingAskQuestions(valid); err != nil {
		t.Fatalf("valid questions rejected: %v", err)
	}
	cases := []struct {
		name      string
		questions []PendingAskQuestion
	}{
		{"empty", nil},
		{"missing question id", []PendingAskQuestion{{Question: "Q", Options: []PendingAskOption{{ID: "o", Label: "A"}}}}},
		{"duplicate question id", []PendingAskQuestion{
			{ID: "q", Question: "Q1", Options: []PendingAskOption{{ID: "o", Label: "A"}}},
			{ID: "q", Question: "Q2", Options: []PendingAskOption{{ID: "o", Label: "B"}}},
		}},
		{"empty prompt", []PendingAskQuestion{{ID: "q", Question: " ", Options: []PendingAskOption{{ID: "o", Label: "A"}}}}},
		{"option missing id", []PendingAskQuestion{{ID: "q", Question: "Q", Options: []PendingAskOption{{Label: "A"}}}}},
		{"option missing label", []PendingAskQuestion{{ID: "q", Question: "Q", Options: []PendingAskOption{{ID: "o", Label: " "}}}}},
		{"duplicate option id", []PendingAskQuestion{{ID: "q", Question: "Q", Options: []PendingAskOption{{ID: "o", Label: "A"}, {ID: "o", Label: "B"}}}}},
		{"no options and no free text", []PendingAskQuestion{{ID: "q", Question: "Q"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePendingAskQuestions(tc.questions)
			if !errors.Is(err, ErrPendingAskQuestionInvalid) {
				t.Fatalf("err = %v, want ErrPendingAskQuestionInvalid", err)
			}
		})
	}

	questions := []PendingAskQuestion{
		{ID: "q_single", Question: "Pick one", Options: []PendingAskOption{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}},
		{ID: "q_multi", Question: "Pick many", MultiSelect: true, Options: []PendingAskOption{{ID: "x", Label: "X"}, {ID: "y", Label: "Y"}}},
		{ID: "q_free", Question: "Explain", AllowFreeText: true},
		{ID: "q_both", Question: "Pick or type", AllowFreeText: true, Options: []PendingAskOption{{ID: "m", Label: "M"}}},
	}
	if err := ValidatePendingAskQuestions(questions); err != nil {
		t.Fatalf("mixed valid questions rejected: %v", err)
	}
	validAnswer := PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
		"q_single": {Selected: []string{"a"}},
		"q_multi":  {Selected: []string{"x", "y"}},
		"q_free":   {FreeText: "because"},
		"q_both":   {Selected: []string{"m"}, FreeText: "custom"},
	}}
	if err := ValidatePendingAskAnswer(questions, validAnswer); err != nil {
		t.Fatalf("valid answer rejected: %v", err)
	}

	badAnswers := []struct {
		name   string
		answer PendingAskAnswer
	}{
		{"empty", PendingAskAnswer{}},
		{"missing question", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {Selected: []string{"a"}},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "ok"},
		}}},
		{"unknown question", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {Selected: []string{"a"}},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "ok"},
			"q_both":   {Selected: []string{"m"}},
			"ghost":    {FreeText: "no"},
		}}},
		{"blank answer", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "ok"},
			"q_both":   {Selected: []string{"m"}},
		}}},
		{"unknown option", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {Selected: []string{"z"}},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "ok"},
			"q_both":   {Selected: []string{"m"}},
		}}},
		{"duplicate option", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {Selected: []string{"a", "a"}},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "ok"},
			"q_both":   {Selected: []string{"m"}},
		}}},
		{"single select multiple", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {Selected: []string{"a", "b"}},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "ok"},
			"q_both":   {Selected: []string{"m"}},
		}}},
		{"free text not allowed", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {FreeText: "custom"},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "ok"},
			"q_both":   {Selected: []string{"m"}},
		}}},
		{"blank free text", PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
			"q_single": {Selected: []string{"a"}},
			"q_multi":  {Selected: []string{"x"}},
			"q_free":   {FreeText: "   "},
			"q_both":   {Selected: []string{"m"}},
		}}},
	}
	for _, tc := range badAnswers {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidatePendingAskAnswer(questions, tc.answer); !errors.Is(err, ErrPendingAskAnswerInvalid) {
				t.Fatalf("err = %v, want ErrPendingAskAnswerInvalid", err)
			}
		})
	}
}

func TestPendingAskAnswerCASAndDeliveryAck(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()
	in := pendingAskNodeQuestionInput()
	in.Questions = []PendingAskQuestion{
		{ID: "q_0", Question: "Choose", Options: []PendingAskOption{{ID: "o_0", Label: "A"}, {ID: "o_1", Label: "B"}}},
		{ID: "q_1", Question: "Tags", MultiSelect: true, Options: []PendingAskOption{{ID: "t_0", Label: "X"}, {ID: "t_1", Label: "Y"}}},
		{ID: "q_2", Question: "Why?", AllowFreeText: true},
	}
	ask, err := store.CreatePendingAsk(ctx, in)
	if err != nil {
		t.Fatalf("create ask: %v", err)
	}
	answers := PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
		"q_0": {Selected: []string{"o_1"}},
		"q_1": {Selected: []string{"t_0", "t_1"}},
		"q_2": {FreeText: "faster"},
	}}
	if _, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{Answers: PendingAskAnswer{Values: map[string]PendingAskAnswerValue{"q_0": {Selected: []string{"o_0"}}}}, AnsweredBy: PendingAskActorRouter}); !errors.Is(err, ErrPendingAskAnswerInvalid) {
		t.Fatalf("invalid answer claim err = %v, want ErrPendingAskAnswerInvalid", err)
	}
	still, err := store.GetPendingAsk(ctx, ask.ID)
	if err != nil || still.Status != PendingAskStatusPending || len(still.Answer.Values) != 0 {
		t.Fatalf("invalid claim changed row: %#v, %v", still, err)
	}

	claimed, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{Answers: answers, AnsweredBy: PendingAskActorUser})
	if err != nil {
		t.Fatalf("claim answer: %v", err)
	}
	if claimed.Status != PendingAskStatusAnswering || claimed.AnswerClaimToken == "" ||
		claimed.AnswerClaimedBy != PendingAskActorUser || claimed.AnswerClaimedAt == nil {
		t.Fatalf("claimed row = %#v", claimed)
	}
	if got := claimed.Answer.Values["q_2"].FreeText; got != "faster" {
		t.Fatalf("answer not persisted: %#v", claimed.Answer)
	}

	if _, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{Answers: answers, AnsweredBy: PendingAskActorRouter}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("second claim err = %v, want ErrPendingAskNotOpen", err)
	}

	// Wrong claim token and wrong delivery target must not close the ask.
	if _, err := store.AcknowledgeAnswerDelivered(ctx, ask.ID, PendingAskDeliveryAck{
		ClaimToken: "wrong", SessionKey: in.SessionKey, ToolCallID: in.ToolCallID,
	}); !errors.Is(err, ErrPendingAskClaimMismatch) {
		t.Fatalf("wrong token err = %v, want ErrPendingAskClaimMismatch", err)
	}
	if _, err := store.AcknowledgeAnswerDelivered(ctx, ask.ID, PendingAskDeliveryAck{
		ClaimToken: claimed.AnswerClaimToken, SessionKey: "other-session", ToolCallID: in.ToolCallID,
	}); !errors.Is(err, ErrPendingAskTargetMismatch) {
		t.Fatalf("wrong session err = %v, want ErrPendingAskTargetMismatch", err)
	}
	if _, err := store.AcknowledgeAnswerDelivered(ctx, ask.ID, PendingAskDeliveryAck{
		ClaimToken: claimed.AnswerClaimToken, SessionKey: in.SessionKey, ToolCallID: "other-call",
	}); !errors.Is(err, ErrPendingAskTargetMismatch) {
		t.Fatalf("wrong tool call err = %v, want ErrPendingAskTargetMismatch", err)
	}
	still, _ = store.GetPendingAsk(ctx, ask.ID)
	if still.Status != PendingAskStatusAnswering {
		t.Fatalf("failed acks changed status to %q", still.Status)
	}

	delivered, err := store.AcknowledgeAnswerDelivered(ctx, ask.ID, PendingAskDeliveryAck{
		ClaimToken: claimed.AnswerClaimToken, SessionKey: in.SessionKey, ToolCallID: in.ToolCallID,
	})
	if err != nil {
		t.Fatalf("ack delivery: %v", err)
	}
	if delivered.Status != PendingAskStatusDelivered || delivered.AnswerDeliveredAt == nil ||
		delivered.AnswerClaimedAt == nil || delivered.EndedAt == nil {
		t.Fatalf("delivered row = %#v", delivered)
	}
	repeated, err := store.AcknowledgeAnswerDelivered(ctx, ask.ID, PendingAskDeliveryAck{
		ClaimToken: claimed.AnswerClaimToken, SessionKey: in.SessionKey, ToolCallID: in.ToolCallID,
	})
	if err != nil || repeated.Status != PendingAskStatusDelivered {
		t.Fatalf("idempotent ack = %#v, %v", repeated, err)
	}
	if _, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{Answers: answers, AnsweredBy: PendingAskActorRouter}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("claim delivered err = %v, want ErrPendingAskNotOpen", err)
	}
	open, err := store.ListOpenPendingAsks(ctx, PendingAskFilter{TaskID: in.TaskID})
	if err != nil || len(open) != 0 {
		t.Fatalf("delivered ask still open: %#v, %v", open, err)
	}
}

func TestPendingAskAnswerAuthorizationAndExpiry(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()
	answers := PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
		"q_0": {Selected: []string{"o_0"}},
	}}

	routerIn := pendingAskNodeQuestionInput()
	routerIn.Source = PendingAskSourceRouter
	routerIn.NodeID = ""
	routerAsk, err := store.CreatePendingAsk(ctx, routerIn)
	if err != nil {
		t.Fatalf("create router ask: %v", err)
	}
	if _, err := store.ClaimQuestionAnswer(ctx, routerAsk.ID, PendingAskAnswerClaim{Answers: answers, AnsweredBy: PendingAskActorRouter}); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("router self-answer err = %v, want ErrPendingAskUnauthorized", err)
	}
	still, _ := store.GetPendingAsk(ctx, routerAsk.ID)
	if still.Status != PendingAskStatusPending {
		t.Fatalf("unauthorized claim changed status to %q", still.Status)
	}
	if _, err := store.ClaimQuestionAnswer(ctx, routerAsk.ID, PendingAskAnswerClaim{Answers: answers, AnsweredBy: PendingAskActorUser}); err != nil {
		t.Fatalf("user answer router ask: %v", err)
	}

	// A router ask cannot be withdrawn by the Router itself.
	if _, err := store.EndPendingAsk(ctx, routerAsk.ID, PendingAskEnd{
		Outcome: PendingAskEndCancelled, Reason: "router_withdraw", ActorRole: PendingAskActorRouter,
	}); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("router withdraw err = %v, want ErrPendingAskUnauthorized", err)
	}

	expiredIn := pendingAskNodeQuestionInput()
	expiredIn.ExpiresAt = ptrTime(store.now().Add(-time.Second))
	expired, err := store.CreatePendingAsk(ctx, expiredIn)
	if err != nil {
		t.Fatalf("create expired ask: %v", err)
	}
	if _, err := store.ClaimQuestionAnswer(ctx, expired.ID, PendingAskAnswerClaim{Answers: answers, AnsweredBy: PendingAskActorRouter}); !errors.Is(err, ErrPendingAskExpired) {
		t.Fatalf("expired claim err = %v, want ErrPendingAskExpired", err)
	}
	after, _ := store.GetPendingAsk(ctx, expired.ID)
	if after.Status != PendingAskStatusExpired || after.EndedAt == nil || after.EndReason != "expired" {
		t.Fatalf("expired row = %#v", after)
	}

	// Ending an answering ask must prevent later delivery acknowledgement.
	endingIn := pendingAskNodeQuestionInput()
	ending, err := store.CreatePendingAsk(ctx, endingIn)
	if err != nil {
		t.Fatalf("create ending ask: %v", err)
	}
	claimed, err := store.ClaimQuestionAnswer(ctx, ending.ID, PendingAskAnswerClaim{Answers: answers, AnsweredBy: PendingAskActorRouter})
	if err != nil {
		t.Fatalf("claim ending ask: %v", err)
	}
	ended, err := store.EndPendingAsk(ctx, ending.ID, PendingAskEnd{
		Outcome: PendingAskEndCancelled, Reason: "node_cancelled", ActorRole: PendingAskActorRouter,
	})
	if err != nil || ended.Status != PendingAskStatusCancelled || ended.EndedAt == nil {
		t.Fatalf("end answering ask = %#v, %v", ended, err)
	}
	if _, err := store.AcknowledgeAnswerDelivered(ctx, ending.ID, PendingAskDeliveryAck{
		ClaimToken: claimed.AnswerClaimToken, SessionKey: endingIn.SessionKey, ToolCallID: endingIn.ToolCallID,
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("ack after end err = %v, want ErrPendingAskNotOpen", err)
	}
}

func TestPendingAskAnswerClaimIsSingleWinner(t *testing.T) {
	store := newPendingAskTestStore(t)
	store.db.SetMaxOpenConns(1)
	ctx := context.Background()
	ask, err := store.CreatePendingAsk(ctx, pendingAskNodeQuestionInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	answers := PendingAskAnswer{Values: map[string]PendingAskAnswerValue{
		"q_0": {Selected: []string{"o_0"}},
	}}
	const workers = 8
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		successes int
		notOpen   int
		otherErr  error
	)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := store.ClaimQuestionAnswer(ctx, ask.ID, PendingAskAnswerClaim{
				Answers: answers, AnsweredBy: PendingAskActorRouter,
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				successes++
			case errors.Is(err, ErrPendingAskNotOpen):
				notOpen++
			default:
				if otherErr == nil {
					otherErr = err
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	if otherErr != nil {
		t.Fatalf("unexpected claim error: %v", otherErr)
	}
	if successes != 1 || notOpen != workers-1 {
		t.Fatalf("successes=%d notOpen=%d, want 1/%d", successes, notOpen, workers-1)
	}
	got, err := store.GetPendingAsk(ctx, ask.ID)
	if err != nil || got.Status != PendingAskStatusAnswering {
		t.Fatalf("final row = %#v, %v", got, err)
	}
}
