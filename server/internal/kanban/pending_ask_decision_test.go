package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func pendingApprovalDecisionInput() PendingAskCreate {
	in := pendingAskApprovalInput()
	in.DecisionID = "decision-ask-1"
	in.CreatedAt = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	exp := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	in.ExpiresAt = &exp
	in.ActionPayload = map[string]any{
		"approved": true,
		"limit":    1,
		"nested":   map[string]any{"n": 1},
	}
	return in
}

func pendingQuestionDecisionInput() PendingAskCreate {
	in := pendingAskNodeQuestionInput()
	in.DecisionID = "decision-question-1"
	in.UserID = "user-1"
	return in
}

func TestPendingAskDecisionRejectsDifferentRequest(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	approvalCases := map[string]func(*PendingAskCreate){
		"action kind":      func(in *PendingAskCreate) { in.ActionKind = "workflow.abort" },
		"action target":    func(in *PendingAskCreate) { in.ActionTarget = map[string]any{"node_id": "gate-2"} },
		"action payload":   func(in *PendingAskCreate) { in.ActionPayload = map[string]any{"approved": false} },
		"action precond":   func(in *PendingAskCreate) { in.ActionPrecondition = map[string]any{"source_revision": "rev-2"} },
		"action summary":   func(in *PendingAskCreate) { in.ActionSummary = "other" },
		"action reason":    func(in *PendingAskCreate) { in.ActionReason = "other" },
		"source":           func(in *PendingAskCreate) { in.Source = PendingAskSourceActionGate },
		"task":             func(in *PendingAskCreate) { in.TaskID = "task-2" },
		"runflow":          func(in *PendingAskCreate) { in.RunflowID = "run-2" },
		"node":             func(in *PendingAskCreate) { in.NodeID = "node-2" },
		"session key":      func(in *PendingAskCreate) { in.SessionKey = "sess-2" },
		"tool call":        func(in *PendingAskCreate) { in.ToolCallID = "call-2" },
		"user identity":    func(in *PendingAskCreate) { in.UserID = "user-2" },
		"origin node":      func(in *PendingAskCreate) { in.OriginNode = "pc-wsl" },
		"root id":          func(in *PendingAskCreate) { in.RootID = "root-2" },
		"caller role":      func(in *PendingAskCreate) { in.CallerRole = "agent" },
		"caller agent":     func(in *PendingAskCreate) { in.CallerAgent = "codex" },
		"caller origin":    func(in *PendingAskCreate) { in.CallerOrigin = "cli" },
		"authorized scope": func(in *PendingAskCreate) { in.AuthorizedScope = []string{"workflow:other"} },
	}
	approval, err := store.CreatePendingAsk(ctx, pendingApprovalDecisionInput())
	if err != nil {
		t.Fatalf("create approval: %v", err)
	}
	for name, mutate := range approvalCases {
		t.Run("approval/"+name, func(t *testing.T) {
			in := pendingApprovalDecisionInput()
			mutate(&in)
			got, err := store.CreatePendingAsk(ctx, in)
			if !errors.Is(err, ErrPendingAskDecisionConflict) {
				t.Fatalf("CreatePendingAsk mismatch = %+v, %v; want ErrPendingAskDecisionConflict", got, err)
			}
			row, getErr := store.GetPendingAsk(ctx, approval.ID)
			if getErr != nil || row.Status != PendingAskStatusPending || row.ActionKind != approval.ActionKind ||
				row.DecisionID != approval.DecisionID {
				t.Fatalf("existing approval changed: %+v, %v", row, getErr)
			}
			assertPendingAskCount(t, store, 1)
		})
	}

	question, err := store.CreatePendingAsk(ctx, pendingQuestionDecisionInput())
	if err != nil {
		t.Fatalf("create question: %v", err)
	}
	questionCases := map[string]func(*PendingAskCreate){
		"question text": func(in *PendingAskCreate) {
			in.Questions[0].Question = "Which database do you prefer?"
		},
		"option label": func(in *PendingAskCreate) {
			in.Questions[0].Options[0].Label = "SQLite3"
		},
		"header":           func(in *PendingAskCreate) { in.Questions[0].Header = "Other" },
		"free text policy": func(in *PendingAskCreate) { in.Questions[0].AllowFreeText = true },
		"multi select":     func(in *PendingAskCreate) { in.Questions[0].MultiSelect = true },
		"user identity":    func(in *PendingAskCreate) { in.UserID = "user-2" },
		"task":             func(in *PendingAskCreate) { in.TaskID = "task-2" },
		"node":             func(in *PendingAskCreate) { in.NodeID = "node-2" },
		"session key":      func(in *PendingAskCreate) { in.SessionKey = "sess-2" },
		"tool call":        func(in *PendingAskCreate) { in.ToolCallID = "call-2" },
		"source":           func(in *PendingAskCreate) { in.Source = PendingAskSourceRouter },
	}
	for name, mutate := range questionCases {
		t.Run("question/"+name, func(t *testing.T) {
			in := pendingQuestionDecisionInput()
			mutate(&in)
			got, err := store.CreatePendingAsk(ctx, in)
			if !errors.Is(err, ErrPendingAskDecisionConflict) {
				t.Fatalf("CreatePendingAsk mismatch = %+v, %v; want ErrPendingAskDecisionConflict", got, err)
			}
			row, getErr := store.GetPendingAsk(ctx, question.ID)
			if getErr != nil || row.Status != PendingAskStatusPending || row.DecisionID != question.DecisionID {
				t.Fatalf("existing question changed: %+v, %v", row, getErr)
			}
			assertPendingAskCount(t, store, 2)
		})
	}
}

func TestPendingAskDecisionReplayKeepsExecutedState(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	base := pendingApprovalDecisionInput()
	first, err := store.CreatePendingAsk(ctx, base)
	if err != nil {
		t.Fatalf("create approval: %v", err)
	}
	if _, err := store.DecideApproval(ctx, first.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: "user-1",
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	claimed, err := store.ClaimApprovalExecution(ctx, first.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-1",
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.CompleteApprovalExecution(ctx, first.ID, PendingAskExecutionCompletion{
		ClaimToken: claimed.ExecutionClaimToken, Succeeded: true, Result: map[string]any{"ok": true},
	}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	// 同请求重放（时间与等价 JSON 数值不同）：返回已执行原行，不产生可再次执行的新行。
	replayIn := pendingApprovalDecisionInput()
	replayExp := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	replayIn.ExpiresAt = &replayExp
	replayIn.CreatedAt = replayIn.CreatedAt.Add(time.Hour)
	replayIn.ActionPayload = map[string]any{
		"nested":   map[string]any{"n": float64(1)},
		"limit":    float64(1),
		"approved": true,
	}
	replay, err := store.CreatePendingAsk(ctx, replayIn)
	if err != nil || replay.ID != first.ID || replay.Status != PendingAskStatusExecuted {
		t.Fatalf("replay = %+v, %v; want executed %s", replay, err, first.ID)
	}
	if replay.ExecutionResultDeliveredAt != nil || replay.ExecutionClaimToken != claimed.ExecutionClaimToken {
		t.Fatalf("replay mutated execution fields: %+v", replay)
	}
	bad := pendingApprovalDecisionInput()
	bad.ActionKind = "workflow.abort"
	if _, err := store.CreatePendingAsk(ctx, bad); !errors.Is(err, ErrPendingAskDecisionConflict) {
		t.Fatalf("terminal mismatch err = %v, want ErrPendingAskDecisionConflict", err)
	}
	byDecision, err := store.GetPendingAskByDecisionID(ctx, base.DecisionID)
	if err != nil || byDecision.ID != first.ID || byDecision.Status != PendingAskStatusExecuted {
		t.Fatalf("by decision = %+v, %v", byDecision, err)
	}
	assertPendingAskCount(t, store, 1)
}

func TestPendingAskDecisionConcurrentReplayIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	in := pendingApprovalDecisionInput()
	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	ids := make([]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got, err := store.CreatePendingAsk(ctx, in)
			ids[i], errs[i] = got.ID, err
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < workers; i++ {
		if errs[i] != nil || ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("worker %d = %q, %v; want shared id %q", i, ids[i], errs[i], ids[0])
		}
	}
	assertPendingAskCount(t, store, 1)
	byDecision, err := store.GetPendingAskByDecisionID(ctx, in.DecisionID)
	if err != nil || byDecision.ID != ids[0] || byDecision.DecisionID != in.DecisionID {
		t.Fatalf("by decision = %+v, %v; want %s", byDecision, err, ids[0])
	}
}

func TestPendingAskDecisionConcurrentConflictIsReported(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	base := pendingApprovalDecisionInput()
	alt := pendingApprovalDecisionInput()
	alt.Kind = PendingAskKindApproval
	alt.ActionKind = "workflow.abort"
	alt.ActionPayload = map[string]any{"approved": false}
	type result struct {
		ask PendingAsk
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, in := range []PendingAskCreate{base, alt} {
		go func(in PendingAskCreate) {
			<-start
			got, err := store.CreatePendingAsk(ctx, in)
			results <- result{ask: got, err: err}
		}(in)
	}
	close(start)
	var winner PendingAsk
	var successes, conflicts int
	for i := 0; i < 2; i++ {
		r := <-results
		switch {
		case r.err == nil:
			successes++
			winner = r.ask
		case errors.Is(r.err, ErrPendingAskDecisionConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent CreatePendingAsk err: %v", r.err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d, want 1/1", successes, conflicts)
	}
	byDecision, err := store.GetPendingAskByDecisionID(ctx, base.DecisionID)
	if err != nil || byDecision.ID != winner.ID || byDecision.ActionKind != winner.ActionKind ||
		byDecision.DecisionID != base.DecisionID {
		t.Fatalf("stored decision ask = %+v, %v; winner %+v", byDecision, err, winner)
	}
	assertPendingAskCount(t, store, 1)
}

func assertPendingAskCount(t *testing.T, store *PendingAskStore, want int) {
	t.Helper()
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pending_asks`).Scan(&count); err != nil {
		t.Fatalf("count pending asks: %v", err)
	}
	if count != want {
		t.Fatalf("pending ask count = %d, want %d", count, want)
	}
}
