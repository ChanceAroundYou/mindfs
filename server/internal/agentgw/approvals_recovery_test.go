package agentgw

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestApprovalExecutorInterruptedExecutingDoesNotReplay pins the crash window
// after the durable executing claim: an interrupted action is unknown, so it
// becomes failed and never reaches the target again.
func TestApprovalExecutorInterruptedExecutingDoesNotReplay(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer node.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes:      func() []Node { return []Node{{Name: "pc-wsl", URL: node.URL}} },
	}))
	a, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "pc-wsl", TargetNode: "pc-wsl", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "s1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE action_approvals SET status = ? WHERE id = ?`, string(ApprovalExecuting), a.ID); err != nil {
		t.Fatalf("simulate crash: %v", err)
	}

	got, err := st.ExecuteApproved(ctx, "", a.ID)
	if !errors.Is(err, ErrApprovalExecutionUnknown) {
		t.Fatalf("ExecuteApproved err = %v, want ErrApprovalExecutionUnknown", err)
	}
	if got.Status != ApprovalFailed || !strings.Contains(got.ExecutionError, "未知") {
		t.Fatalf("recovered row = %+v, want failed with unknown result", got)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("target calls = %d, interrupted approval must not replay", got)
	}
	if _, err := st.ExecuteApproved(ctx, "", a.ID); !errors.Is(err, ErrApprovalAlreadyDecided) {
		t.Fatalf("second ExecuteApproved err = %v, want ErrApprovalAlreadyDecided", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("second call reached target %d times", got)
	}
}

func TestApprovalStoreRecoverInterruptedExecutionsIsBatchAndIdempotent(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)
	var ids []string
	for i := 0; i < 2; i++ {
		a, err := st.Create(ctx, ApprovalRequest{OriginNode: "pc-wsl", ActionKind: "session.delete", TTL: time.Hour})
		if err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
		if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
			t.Fatalf("Decide %d: %v", i, err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE action_approvals SET status = ? WHERE id = ?`, string(ApprovalExecuting), a.ID); err != nil {
			t.Fatalf("simulate crash %d: %v", i, err)
		}
		ids = append(ids, a.ID)
	}
	pending, err := st.Create(ctx, ApprovalRequest{OriginNode: "pc-wsl", ActionKind: "session.delete", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Create pending: %v", err)
	}
	changed, err := st.RecoverInterruptedExecutions(ctx)
	if err != nil || changed != 2 {
		t.Fatalf("RecoverInterruptedExecutions = %d, %v; want 2, nil", changed, err)
	}
	for _, id := range ids {
		got, err := st.Get(ctx, "", id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if got.Status != ApprovalFailed || !strings.Contains(got.ExecutionError, "未知") {
			t.Fatalf("recovered %s = %+v, want failed/unknown", id, got)
		}
	}
	gotPending, err := st.Get(ctx, "", pending.ID)
	if err != nil || gotPending.Status != ApprovalPending {
		t.Fatalf("pending changed: %+v, %v", gotPending, err)
	}
	changed, err = st.RecoverInterruptedExecutions(ctx)
	if err != nil || changed != 0 {
		t.Fatalf("second RecoverInterruptedExecutions = %d, %v; want 0, nil", changed, err)
	}
}

func TestApprovalExecutorConcurrentCallDoesNotFailLiveExecution(t *testing.T) {
	ctx := context.Background()
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		close(entered)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer node.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes:      func() []Node { return []Node{{Name: "pc-wsl", URL: node.URL}} },
	}))
	a, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "pc-wsl", TargetNode: "pc-wsl", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "s1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := st.ExecuteApproved(ctx, "", a.ID)
		first <- err
	}()
	<-entered
	if _, err := st.ExecuteApproved(ctx, "", a.ID); !errors.Is(err, ErrApprovalAlreadyDecided) {
		t.Fatalf("concurrent ExecuteApproved err = %v, want ErrApprovalAlreadyDecided", err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first ExecuteApproved: %v", err)
	}
	got, err := st.Get(ctx, "", a.ID)
	if err != nil || got.Status != ApprovalExecuted {
		t.Fatalf("final approval = %+v, %v; want executed", got, err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("target calls = %d, want 1", got)
	}
}

func TestApprovalExecutorFinishWriteFailureIsUnknownNotSuccess(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer node.Close()

	st := newApprovalStore(t)
	st.SetRouter(testRouter(t, RouterConfig{
		PrimaryURL: "http://controller.invalid",
		Nodes:      func() []Node { return []Node{{Name: "pc-wsl", URL: node.URL}} },
	}))
	a, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "pc-wsl", TargetNode: "pc-wsl", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "s1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := st.Decide(ctx, "", a.ID, true, "", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `CREATE TRIGGER fail_finish BEFORE UPDATE OF status ON action_approvals
		WHEN OLD.status = 'executing' AND NEW.status IN ('executed', 'failed')
		BEGIN SELECT RAISE(ABORT, 'finish writeback failed'); END`); err != nil {
		t.Fatalf("create finish-failure trigger: %v", err)
	}
	got, err := st.ExecuteApproved(ctx, "", a.ID)
	if !errors.Is(err, ErrApprovalExecutionUnknown) {
		t.Fatalf("ExecuteApproved err = %v, want ErrApprovalExecutionUnknown", err)
	}
	if got.Status != ApprovalExecuting {
		t.Fatalf("status after write failure = %q, want executing", got.Status)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("target calls = %d, want 1 (the action was attempted once)", got)
	}
	if _, err := st.db.ExecContext(ctx, `DROP TRIGGER fail_finish`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	changed, err := st.RecoverInterruptedExecutions(ctx)
	if err != nil || changed != 1 {
		t.Fatalf("RecoverInterruptedExecutions = %d, %v; want 1, nil", changed, err)
	}
	got, err = st.Get(ctx, "", a.ID)
	if err != nil || got.Status != ApprovalFailed || !strings.Contains(got.ExecutionError, "未知") {
		t.Fatalf("recovered row = %+v, %v; want failed/unknown", got, err)
	}
}
