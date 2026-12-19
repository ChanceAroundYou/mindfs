package agentgw

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func approvalDecisionRequest() ApprovalRequest {
	return ApprovalRequest{
		UserID:        "acct-1",
		OriginNode:    "home",
		OriginRootID:  "root-1",
		OriginSession: "sess-1",
		OriginTaskID:  "task-1",
		CallerRole:    "router",
		CallerAgent:   "claude",
		Reason:        "maintenance",
		TargetNode:    "home",
		TargetRootID:  "root-1",
		ActionKind:    "session.delete",
		Summary:       "Delete session sess-1",
		Payload: map[string]any{
			"session_key": "sess-1",
			"limit":       1,
			"nested":      map[string]any{"n": 1},
		},
		Precondition: map[string]any{"updated_at": "2026-12-19T00:00:00Z"},
		DecisionID:   "decision-1",
		TTL:          time.Hour,
	}
}

func TestApprovalCreateRejectsDecisionReuseForDifferentRequest(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	base := approvalDecisionRequest()
	first, err := st.Create(ctx, base)
	if err != nil {
		t.Fatalf("first Create: %v", err)
	}
	cases := map[string]func(*ApprovalRequest){
		"action kind":    func(in *ApprovalRequest) { in.ActionKind = "session.restore" },
		"target node":    func(in *ApprovalRequest) { in.TargetNode = "pc-wsl" },
		"target root":    func(in *ApprovalRequest) { in.TargetRootID = "root-2" },
		"payload":        func(in *ApprovalRequest) { in.Payload = map[string]any{"session_key": "sess-2"} },
		"precondition":   func(in *ApprovalRequest) { in.Precondition = map[string]any{"updated_at": "2026-12-19T01:00:00Z"} },
		"user identity":  func(in *ApprovalRequest) { in.UserID = "acct-2" },
		"origin node":    func(in *ApprovalRequest) { in.OriginNode = "pc-wsl" },
		"origin root":    func(in *ApprovalRequest) { in.OriginRootID = "root-2" },
		"origin session": func(in *ApprovalRequest) { in.OriginSession = "sess-2" },
		"origin task":    func(in *ApprovalRequest) { in.OriginTaskID = "task-2" },
		"caller role":    func(in *ApprovalRequest) { in.CallerRole = "agent" },
		"caller agent":   func(in *ApprovalRequest) { in.CallerAgent = "codex" },
		"reason":         func(in *ApprovalRequest) { in.Reason = "other" },
		"summary":        func(in *ApprovalRequest) { in.Summary = "Delete another session" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := approvalDecisionRequest()
			mutate(&in)
			got, err := st.Create(ctx, in)
			if !errors.Is(err, ErrApprovalDecisionConflict) {
				t.Fatalf("Create mismatch = %+v, %v; want ErrApprovalDecisionConflict", got, err)
			}
			row, getErr := st.Get(ctx, "acct-1", first.ID)
			if getErr != nil || row.Status != ApprovalPending || row.ActionKind != base.ActionKind ||
				row.DecisionID != base.DecisionID {
				t.Fatalf("existing row changed: %+v, %v", row, getErr)
			}
			var count int
			if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM action_approvals`).Scan(&count); err != nil {
				t.Fatalf("count rows: %v", err)
			}
			if count != 1 {
				t.Fatalf("row count = %d, want 1", count)
			}
		})
	}
}

func TestApprovalCreateDecisionReplayKeepsTerminalState(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	base := approvalDecisionRequest()
	first, err := st.Create(ctx, base)
	if err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if _, err := st.Decide(ctx, "acct-1", first.ID, false, "no", "user"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	// 同请求以不同 TTL 与等价 JSON 数值重放：返回原行，终态不变。
	replayIn := approvalDecisionRequest()
	replayIn.TTL = 2 * time.Hour
	replayIn.Payload = map[string]any{
		"nested":      map[string]any{"n": float64(1)},
		"limit":       float64(1),
		"session_key": "sess-1",
	}
	again, err := st.Create(ctx, replayIn)
	if err != nil || again.ID != first.ID || again.Status != ApprovalRejected || again.DecidedAt == nil {
		t.Fatalf("replay = %+v, %v; want rejected original %s", again, err, first.ID)
	}
	// 终态旧行遇到不同请求：报冲突，不新建可再次执行的行，decision 关联保留。
	bad := approvalDecisionRequest()
	bad.ActionKind = "session.restore"
	if _, err := st.Create(ctx, bad); !errors.Is(err, ErrApprovalDecisionConflict) {
		t.Fatalf("terminal mismatch err = %v, want ErrApprovalDecisionConflict", err)
	}
	row, err := st.Get(ctx, "acct-1", first.ID)
	if err != nil || row.Status != ApprovalRejected || row.DecisionID != base.DecisionID {
		t.Fatalf("terminal row after conflict = %+v, %v", row, err)
	}
	var count int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM action_approvals`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("row count after replay/conflict = %d, %v; want 1", count, err)
	}
}

func TestApprovalCreateDecisionConcurrentReplayIsIdempotent(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	in := approvalDecisionRequest()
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
			a, err := st.Create(ctx, in)
			ids[i], errs[i] = a.ID, err
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < workers; i++ {
		if errs[i] != nil || ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("worker %d = %q, %v; want shared id %q", i, ids[i], errs[i], ids[0])
		}
	}
	var count int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM action_approvals`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("row count = %d, %v; want 1", count, err)
	}
	byDecision, err := st.byDecisionID(ctx, in.DecisionID)
	if err != nil || byDecision.ID != ids[0] || byDecision.DecisionID != in.DecisionID {
		t.Fatalf("by decision = %+v, %v; want %s", byDecision, err, ids[0])
	}
}

func TestApprovalCreateDecisionConcurrentConflictIsReported(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	base := approvalDecisionRequest()
	alt := approvalDecisionRequest()
	alt.ActionKind = "session.restore"
	alt.Payload = map[string]any{"session_key": "sess-1", "limit": 2}
	type result struct {
		a   Approval
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, in := range []ApprovalRequest{base, alt} {
		go func(in ApprovalRequest) {
			<-start
			a, err := st.Create(ctx, in)
			results <- result{a: a, err: err}
		}(in)
	}
	close(start)
	var winner Approval
	var successes, conflicts int
	for i := 0; i < 2; i++ {
		r := <-results
		switch {
		case r.err == nil:
			successes++
			winner = r.a
		case errors.Is(r.err, ErrApprovalDecisionConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent Create err: %v", r.err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d, want 1/1", successes, conflicts)
	}
	row, err := st.byDecisionID(ctx, base.DecisionID)
	if err != nil || row.ID != winner.ID || row.ActionKind != winner.ActionKind ||
		row.DecisionID != base.DecisionID {
		t.Fatalf("stored decision row = %+v, %v; winner %+v", row, err, winner)
	}
	var count int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM action_approvals`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("row count = %d, %v; want 1", count, err)
	}
}
