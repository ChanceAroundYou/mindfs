package api

import (
	"net/http"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
)

func escalatePath(f *governanceFixture) string {
	return "/local/api/agent/tasks/" + f.taskID + "/escalate"
}

func TestEscalateCoordinateAppendsWorkerRequestAndYields(t *testing.T) {
	f := newGovernanceFixture(t)
	f.svc.SetRouterConfig(kanban.RouterConfig{Mode: kanban.RouterModeCoordinate})

	rec := f.do(t, http.MethodPost, escalatePath(f), f.workerTok,
		`{"action":"skip_node","target":{"node_id":"verify"},"reason":"fixture unavailable"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["action_status"] != "escalated" {
		t.Fatalf("action_status = %v: %s", body["action_status"], rec.Body.String())
	}
	if body["yield_required"] != true {
		t.Fatalf("yield_required = %v, want true", body["yield_required"])
	}
	if id, _ := body["event_id"].(string); !strings.HasPrefix(id, "revt_") {
		t.Fatalf("event_id = %v, want revt_ prefix", body["event_id"])
	}
	if f.approvals.calls != nil {
		t.Fatalf("coordinate escalation must not create approval: %+v", f.approvals.calls)
	}
}

func TestEscalateNonCoordinateFallsBackToApproval(t *testing.T) {
	f := newGovernanceFixture(t)

	rec := f.do(t, http.MethodPost, escalatePath(f), f.workerTok,
		`{"action":"skip_node","target":{"node_id":"verify"},"reason":"fixture unavailable"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["action_status"] != "pending_approval" {
		t.Fatalf("action_status = %v: %s", body["action_status"], rec.Body.String())
	}
	if body["fallback_reason"] != "router_not_coordinate" {
		t.Fatalf("fallback_reason = %v", body["fallback_reason"])
	}
	call, ok := f.approvals.lastCall()
	if !ok {
		t.Fatal("approval was not created")
	}
	if call.ActionKind != "skip_node" || call.OriginTaskID != f.taskID || call.OriginRootID != f.root.ID || call.Reason == "" {
		t.Fatalf("approval request mismatch: %+v", call)
	}
}

func TestEscalateSupervisionDisabledFallsBackToApproval(t *testing.T) {
	f := newGovernanceFixture(t)
	f.svc.SetRouterConfig(kanban.RouterConfig{
		Mode:        kanban.RouterModeCoordinate,
		Supervision: kanban.RouterSupervisionConfig{Mode: kanban.RouterSupervisionOff},
	})

	for _, action := range []string{"retry_node", "task.retry_node"} {
		rec := f.do(t, http.MethodPost, escalatePath(f), f.workerTok,
			`{"action":"`+action+`","target":{"node_id":"verify"},"reason":"fixture unavailable"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("action %q status = %d, want 202: %s", action, rec.Code, rec.Body.String())
		}
		body := decodeGovernanceBody(t, rec)
		if body["action_status"] != "pending_approval" {
			t.Fatalf("action %q action_status = %v: %s", action, body["action_status"], rec.Body.String())
		}
		if body["fallback_reason"] != "router_supervision_disabled" {
			t.Fatalf("action %q fallback_reason = %v, want router_supervision_disabled", action, body["fallback_reason"])
		}
	}
	if len(f.approvals.calls) != 2 {
		t.Fatalf("approvals = %d, want 2", len(f.approvals.calls))
	}
}

func TestEscalateWithoutApprovalStoreReturns501(t *testing.T) {
	f := newGovernanceFixture(t)
	f.handler.ApprovalCreator = nil

	rec := f.do(t, http.MethodPost, escalatePath(f), f.workerTok,
		`{"action":"skip_node","reason":"fixture unavailable"}`)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["error"] != "approval_store_not_ready" {
		t.Fatalf("error = %v", body["error"])
	}
}

func TestEscalateValidatesRequest(t *testing.T) {
	f := newGovernanceFixture(t)
	for _, payload := range []string{
		`{"reason":"no action"}`,
		`{"action":"skip_node"}`,
	} {
		rec := f.do(t, http.MethodPost, escalatePath(f), f.workerTok, payload)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("payload %s status = %d, want 400: %s", payload, rec.Code, rec.Body.String())
		}
	}
}
