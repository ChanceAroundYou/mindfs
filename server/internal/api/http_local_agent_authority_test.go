package api

import (
	"net/http"
	"net/url"
	"testing"

	"mindfs/server/internal/actionclass"
)

// TestLCAuthorityAPIGateway verifies the /local/api/agent choke point invokes
// the shared actionclass Authorizer before policy/forwarding. With 1b not yet
// integrated, UnavailableOwnership denies cross-node/out-of-root actions
// fail-closed while ordinary same-root worker writes and approval flows keep
// their existing behavior.
func TestLCAuthorityAPIGateway(t *testing.T) {
	f := newGovernanceFixture(t)
	f.handler.LocalAgentAuthority = actionclass.NewAuthorizer(nil, nil)

	crossNode := "/local/api/agent/tasks/" + f.taskID + "/archive?node=remote&root=" +
		url.QueryEscape(f.root.ID) + "&confirm=true&reason=why"
	rec := f.do(t, http.MethodPost, crossNode, f.chatTok,
		`{"root_id":"`+f.root.ID+`","archived":true}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-node status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	body := decodeGovernanceBody(t, rec)
	if body["action_status"] != "fail_closed" || body["code"] != string(actionclass.CodeOwnershipUnavailable) {
		t.Fatalf("cross-node fail-closed body = %v", body)
	}

	crossRoot := "/local/api/agent/tasks/" + f.taskID + "/archive?root=other-root"
	rec = f.do(t, http.MethodPost, crossRoot, f.workerTok,
		`{"root_id":"other-root","archived":true}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-root status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	body = decodeGovernanceBody(t, rec)
	if body["action_status"] != "fail_closed" || body["code"] != string(actionclass.CodeScopeViolation) {
		t.Fatalf("cross-root fail-closed body = %v", body)
	}

	allowed := "/local/api/agent/tasks/" + f.taskID + "/messages?reason=" +
		url.QueryEscape("progressing my own task")
	rec = f.do(t, http.MethodPost, allowed, f.workerTok,
		`{"root_id":"`+f.root.ID+`","body":"progress"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-root worker message status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	rec = f.do(t, http.MethodDelete, "/local/api/agent/tasks/"+f.taskID, f.chatTok, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("approval flow status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
}
