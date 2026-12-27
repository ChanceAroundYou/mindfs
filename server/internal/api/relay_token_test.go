package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

func signedRelayRequest(t *testing.T, method, target, token, instance string, body []byte) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.RequestURI = "" // httptest 的请求不能直接交给 http.Client
	payload := body
	if len(payload) == 0 {
		payload = []byte(req.URL.RawQuery)
	}
	if err := controlsync.SignSyncRequest(req, token, instance, payload, time.Now()); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return req
}

func TestWorkerTunnelWithDedicatedRelayToken(t *testing.T) {
	const controlToken = "control-token"
	h, hub, srv, store := newPrimaryRelay(t, controlToken)
	issued, err := store.IssueRelayToken(context.Background(), "worker-01", "worker", "worker-01", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	client, err := controlsync.NewTunnelClient(controlsync.TunnelOptions{
		PrimaryURL:        srv.URL,
		Token:             issued.Token,
		InstanceID:        "worker-01",
		Name:              "worker-01",
		Role:              "worker",
		CAFile:            writeTestCA(t, srv),
		HeartbeatInterval: 200 * time.Millisecond,
	}, edgeHTTPFace(t))
	if err != nil {
		t.Fatalf("NewTunnelClient: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go client.Run(ctx)
	waitTunnelReady(t, hub, client, "worker-01", 5*time.Second)

	body := getViaRelay(t, srv.URL+"/relay/"+client.Status().Name+"/api/whoami", 10*time.Second)
	if !strings.Contains(string(body), "hasee") {
		t.Fatalf("worker relay body = %s", body)
	}
	if got := h.ControlSyncRelay.(*testRelayService).LastRole(); got != "worker" {
		t.Fatalf("OnTunnelUp role = %q, want worker", got)
	}
}

func TestRelayTokenRoleMustMatchRecord(t *testing.T) {
	const controlToken = "control-token-role"
	_, _, srv, store := newPrimaryRelay(t, controlToken)
	issued, err := store.IssueRelayToken(context.Background(), "worker-02", "worker", "worker-02", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	target := srv.URL + "/api/control-sync/relay/tunnel?instance_id=worker-02&name=worker-02&role=edge"
	req := signedRelayRequest(t, http.MethodGet, target, issued.Token, "worker-02", nil)
	resp, err := insecureClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("role mismatch status = %d, want 401", resp.StatusCode)
	}

	// 控制面 token 也不能拿去声明 worker 角色。
	legacyTarget := srv.URL + "/api/control-sync/relay/tunnel?instance_id=worker-02&name=worker-02&role=worker"
	legacy := signedRelayRequest(t, http.MethodGet, legacyTarget, controlToken, "worker-02", nil)
	resp2, err := insecureClient().Do(legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		b, _ := io.ReadAll(resp2.Body)
		t.Fatalf("legacy worker claim status = %d, want 401: %s", resp2.StatusCode, b)
	}
}

func TestRelayTokenCannotPushControlSync(t *testing.T) {
	const controlToken = "control-token-push"
	h, _, _, store := newPrimaryRelay(t, controlToken)
	issued, err := store.IssueRelayToken(context.Background(), "worker-03", "worker", "worker-03", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"domains":{}}`)
	guard := h.requireSyncToken(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	rec := httptest.NewRecorder()
	guard(rec, signedRelayRequest(t, http.MethodPost, "/api/control-sync/push", issued.Token, "worker-03", body))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("relay token push status = %d, want 401", rec.Code)
	}
	rec2 := httptest.NewRecorder()
	guard(rec2, signedRelayRequest(t, http.MethodPost, "/api/control-sync/push", controlToken, "", body))
	if rec2.Code != http.StatusOK {
		t.Fatalf("control token push status = %d, want 200", rec2.Code)
	}
}

func TestEnrollmentTokenRoutesAreControllerOnly(t *testing.T) {
	const controlToken = "control-token-enroll"
	h, _, _, store := newPrimaryRelay(t, controlToken)
	routes := h.Routes()
	body := []byte(`{"instance_id":"worker-04","role":"worker","name":"worker-04","ttl_hours":1}`)

	for _, role := range []nodeinfo.Role{nodeinfo.RoleWorker, nodeinfo.RoleEdge} {
		h.NodeRole = role
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, signedRelayRequest(t, http.MethodPost, "/api/enrollment/tokens", controlToken, "", body))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s issue status = %d, want 403", role, rec.Code)
		}
	}

	h.NodeRole = nodeinfo.RoleController
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, signedRelayRequest(t, http.MethodPost, "/api/enrollment/tokens", controlToken, "", body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("controller issue status = %d: %s", rec.Code, rec.Body.String())
	}
	var issued enrollmentTokenResponse
	if err := json.NewDecoder(bytes.NewReader(rec.Body.Bytes())).Decode(&issued); err != nil {
		t.Fatalf("decode issue response: %v", err)
	}
	if issued.Token == "" || issued.Role != "worker" || issued.InstanceID != "worker-04" {
		t.Fatalf("issue response = %+v", issued)
	}
	if _, err := store.VerifyRelayToken(context.Background(), "worker-04", issued.Token, time.Now()); err != nil {
		t.Fatalf("issued token does not verify: %v", err)
	}

	listRec := httptest.NewRecorder()
	routes.ServeHTTP(listRec, signedRelayRequest(t, http.MethodGet, "/api/enrollment/tokens", controlToken, "", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", listRec.Code, listRec.Body.String())
	}
	list, err := io.ReadAll(listRec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(list, []byte("worker-04")) || bytes.Contains(list, []byte(issued.Token)) {
		t.Fatalf("list leaked or omitted token: %s", list)
	}

	revokeRec := httptest.NewRecorder()
	routes.ServeHTTP(revokeRec, signedRelayRequest(t, http.MethodDelete, "/api/enrollment/tokens/worker-04", controlToken, "", nil))
	if revokeRec.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d: %s", revokeRec.Code, revokeRec.Body.String())
	}
	if _, err := store.VerifyRelayToken(context.Background(), "worker-04", issued.Token, time.Now()); err == nil {
		t.Fatal("revoked token still verifies")
	}
}
