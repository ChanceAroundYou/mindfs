package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mindfs/server/internal/agentgw"
)

func TestRespondApprovalErrorMapsConflictsTo409(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{agentgw.ErrApprovalDecisionConflict, "approval_decision_conflict"},
		{agentgw.ErrPreconditionFailed, "precondition_failed"},
		{agentgw.ErrApprovalAlreadyDecided, "approval_already_decided"},
		{agentgw.ErrApprovalExecutionUnknown, "approval_execution_unknown"},
	} {
		rec := httptest.NewRecorder()
		respondApprovalError(rec, tc.err)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%v status = %d, want 409: %s", tc.err, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %v body: %v", tc.err, err)
		}
		if body["code"] != tc.code {
			t.Fatalf("%v code = %v, want %s (body %s)", tc.err, body["code"], tc.code, rec.Body.String())
		}
	}
}

func TestApprovalCreateConflictMapsTo409(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{agentgw.ErrApprovalDecisionConflict, "approval_decision_conflict"},
		{agentgw.ErrPreconditionFailed, "precondition_failed"},
	} {
		f := newGovernanceFixture(t)
		f.approvals.err = tc.err
		rec := f.do(t, http.MethodDelete, "/local/api/agent/tasks/"+f.taskID, f.chatTok, `{"reason":"cleanup"}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%v status = %d, want 409: %s", tc.err, rec.Code, rec.Body.String())
		}
		body := decodeGovernanceBody(t, rec)
		if body["code"] != tc.code {
			t.Fatalf("%v code = %v, want %s", tc.err, body["code"], tc.code)
		}

		f2 := newGovernanceFixture(t)
		f2.approvals.err = tc.err
		rec = f2.do(t, http.MethodPost, escalatePath(f2), f2.workerTok,
			`{"action":"skip_node","target":{"node_id":"verify"},"reason":"fixture unavailable"}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("escalate %v status = %d, want 409: %s", tc.err, rec.Code, rec.Body.String())
		}
		body = decodeGovernanceBody(t, rec)
		if body["code"] != tc.code {
			t.Fatalf("escalate %v code = %v, want %s", tc.err, body["code"], tc.code)
		}
	}
}
