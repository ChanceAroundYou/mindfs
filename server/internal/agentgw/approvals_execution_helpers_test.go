package agentgw

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestApprovalStoreDecisionLookupDeleteAndUnknownMark(t *testing.T) {
	ctx := context.Background()
	st := newApprovalStore(t)

	created, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
		DecisionID: "decision-helper-1",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	found, err := st.GetByDecisionID(ctx, "decision-helper-1")
	if err != nil || found.ID != created.ID {
		t.Fatalf("GetByDecisionID = %+v, %v; want %s", found, err, created.ID)
	}
	if _, err := st.GetByDecisionID(ctx, "decision-missing"); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("missing decision lookup err = %v, want not found", err)
	}
	if err := st.DeletePendingApproval(ctx, "", created.ID); err != nil {
		t.Fatalf("DeletePendingApproval: %v", err)
	}
	if _, err := st.Get(ctx, "", created.ID); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("Get after delete err = %v, want not found", err)
	}
	if _, err := st.GetByDecisionID(ctx, "decision-helper-1"); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("decision lookup after delete err = %v, want not found", err)
	}

	approved, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create approved case: %v", err)
	}
	if _, err := st.Decide(ctx, "", approved.ID, true, "ok", "browser"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	marked, err := st.MarkExecutionUnknown(ctx, "", approved.ID, "server_restarted")
	if err != nil {
		t.Fatalf("MarkExecutionUnknown: %v", err)
	}
	if marked.Status != ApprovalFailed || !strings.Contains(marked.ExecutionError, "未知") ||
		!ApprovalExecutionInterrupted(marked) {
		t.Fatalf("marked approval = %+v, want failed unknown", marked)
	}
	if _, err := st.Decide(ctx, "", approved.ID, false, "", "browser"); !errors.Is(err, ErrApprovalAlreadyDecided) {
		t.Fatalf("Decide after unknown err = %v, want already decided", err)
	}
	if err := st.DeletePendingApproval(ctx, "", approved.ID); !errors.Is(err, ErrApprovalAlreadyDecided) {
		t.Fatalf("Delete non-pending err = %v, want already decided", err)
	}

	pendingUnknown, err := st.Create(ctx, ApprovalRequest{
		OriginNode: "home", TargetNode: "home", ActionKind: "session.delete",
		Payload: map[string]any{"session_key": "sess1"}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create pending unknown case: %v", err)
	}
	markedPending, err := st.MarkExecutionUnknown(ctx, "", pendingUnknown.ID, "pending_ask_execution_unknown")
	if err != nil {
		t.Fatalf("MarkExecutionUnknown pending: %v", err)
	}
	if markedPending.Status != ApprovalFailed || !ApprovalExecutionInterrupted(markedPending) {
		t.Fatalf("marked pending approval = %+v, want failed unknown", markedPending)
	}
	if _, err := st.Decide(ctx, "", pendingUnknown.ID, true, "", "browser"); !errors.Is(err, ErrApprovalAlreadyDecided) {
		t.Fatalf("Decide after pending unknown err = %v, want already decided", err)
	}
}
