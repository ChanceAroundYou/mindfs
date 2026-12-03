package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

func TestSnapshotAuthorization(t *testing.T) {
	const syncToken = "sync-token"
	const relayToken = "relay-token"
	svc := &fakeTransferService{targets: map[string]bool{"worker-new": true}, snapshot: controlsync.ControlPlaneSnapshot{
		SchemaVersion: 1, Generation: 3, HeadRev: 9, SnapshotHash: "deadbeef",
	}}
	relays := fakeRelayVerifier{"worker-new": relayToken, "other": "other-token"}
	h := transferTestHandler(svc, nodeinfo.RoleController, nil, relays).Routes()

	for _, tc := range []struct {
		name, token, instance, role string
		targetRole                  string
		transferID                  string
		want                        int
	}{
		{name: "target legacy edge", token: syncToken, instance: "worker-new", role: "edge", targetRole: "edge", transferID: "tr_1", want: http.StatusOK},
		{name: "non-target legacy edge", token: syncToken, instance: "other", role: "edge", targetRole: "edge", transferID: "tr_1", want: http.StatusForbidden},
		{name: "legacy edge without transfer id", token: syncToken, instance: "worker-new", role: "edge", targetRole: "edge", want: http.StatusForbidden},
		{name: "legacy edge wrong role", token: syncToken, instance: "worker-new", role: "edge", targetRole: "worker", transferID: "tr_1", want: http.StatusForbidden},
		{name: "target relay token", token: relayToken, instance: "worker-new", role: "worker", targetRole: "worker", transferID: "tr_1", want: http.StatusOK},
		{name: "other relay token", token: "other-token", instance: "other", role: "worker", targetRole: "worker", transferID: "tr_1", want: http.StatusForbidden},
		{name: "no token", instance: "worker-new", role: "worker", targetRole: "worker", transferID: "tr_1", want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc.tr = controlsync.Transfer{ID: "tr_1", ToInstanceID: "worker-new", TargetRole: tc.targetRole, State: controlsync.TransferStandby}
			q := url.Values{"base_rev": {"2"}, "role": {tc.role}}
			if tc.transferID != "" {
				q.Set("transfer_id", tc.transferID)
			}
			req := localTransferRequest(http.MethodGet, "/api/control-sync/snapshot?"+q.Encode(), nil)
			signQueryRequest(t, req, tc.token, tc.instance)
			rec := serveHTTP(h, req)
			if rec.Code != tc.want {
				t.Fatalf("code = %d want %d body = %s", rec.Code, tc.want, rec.Body.String())
			}
			if rec.Code == http.StatusOK {
				var out map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["generation"] != float64(3) {
					t.Fatalf("snapshot body = %s err = %v", rec.Body.String(), err)
				}
				if out["head_rev"] != float64(9) || out["snapshot_hash"] != "deadbeef" {
					t.Fatalf("snapshot meta = %s", rec.Body.String())
				}
				wantToken := tc.token == relayToken
				if got, ok := out["control_sync_token"]; ok != wantToken || (wantToken && got != syncToken) {
					t.Fatalf("control_sync_token = %v present=%v want=%v body=%s", got, ok, wantToken, rec.Body.String())
				}
			}
		})
	}
	svc.targets = map[string]bool{}
	req := localTransferRequest(http.MethodGet, "/api/control-sync/snapshot?base_rev=2&transfer_id=tr_1&role=worker", nil)
	signQueryRequest(t, req, relayToken, "worker-new")
	if rec := serveHTTP(h, req); rec.Code != http.StatusForbidden {
		t.Fatalf("non-target relay code = %d", rec.Code)
	}
}

func TestTransferGuardFreezeAndDataPlane(t *testing.T) {
	guard := NewControllerTransferGuard()
	guard.Freeze("tr_1", []string{"u_1"})
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	router := guard.Middleware(next)
	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/api/preferences?user=u_1", http.StatusLocked},
		{http.MethodPut, "/api/preferences?user=u_1", http.StatusLocked},
		{http.MethodPost, "/api/preferences?user=u_2", http.StatusLocked},
		{http.MethodPut, "/api/users/u2?user=u_other", http.StatusLocked},
		{http.MethodPost, "/api/preferences", http.StatusLocked},
		{http.MethodGet, "/api/dirs?user=u_1", http.StatusOK},
		{http.MethodPost, "/api/control-plane/transfer/tr_1/commit", http.StatusOK},
		{http.MethodPost, "/api/control-sync/push", http.StatusLocked},
		{http.MethodPost, "/api/control-sync/push?user=u_1", http.StatusLocked},
		{http.MethodGet, "/api/control-sync/pull", http.StatusOK},
		{http.MethodGet, "/api/control-plane/transfer", http.StatusOK},
		{http.MethodHead, "/api/preferences", http.StatusOK},
		{http.MethodOptions, "/api/preferences", http.StatusOK},
		{"COPY", "/api/preferences?user=u_other", http.StatusLocked},
		{http.MethodPost, "/local/api/profiles/activate", http.StatusOK},
		{http.MethodPost, "/api/sessions/message", http.StatusOK},
	}
	for _, tc := range cases {
		rec := serveHTTP(router, localTransferRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s code = %d want %d body = %s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
		if tc.want == http.StatusLocked && !strings.Contains(rec.Body.String(), "control_plane_quiesced") {
			t.Errorf("%s %s body = %s", tc.method, tc.path, rec.Body.String())
		}
	}
	guard.Unfreeze("tr_1")
	if rec := serveHTTP(router, localTransferRequest(http.MethodPost, "/api/preferences?user=u_1", nil)); rec.Code != http.StatusOK {
		t.Fatalf("after abort code = %d", rec.Code)
	}
}

func TestTransferGuardConflictBlocksWritesButKeepsReads(t *testing.T) {
	guard := NewControllerTransferGuard()
	guard.BlockAccounts([]string{"u_1"})
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	router := guard.Middleware(next)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/preferences?user=u_1", http.StatusConflict},
		{http.MethodPost, "/api/users?user=u_1", http.StatusConflict},
		{http.MethodPost, "/api/users/u2?user=u_other", http.StatusConflict},
		{http.MethodPut, "/api/users/u2?user=u_other", http.StatusConflict},
		{http.MethodGet, "/api/preferences?user=u_2", http.StatusOK},
		{http.MethodGet, "/api/control-plane/bindings", http.StatusOK},
		{http.MethodGet, "/api/dirs?user=u_1", http.StatusOK},
		// 复制面的读不能被单账户冲突拖垮；push 是写，必须挡。
		{http.MethodGet, "/api/control-sync/head", http.StatusOK},
		{http.MethodGet, "/api/control-sync/changes", http.StatusOK},
		{http.MethodGet, "/api/control-sync/pull", http.StatusOK},
		{http.MethodPost, "/api/control-sync/push", http.StatusConflict},
		{http.MethodHead, "/api/preferences?user=u_2", http.StatusOK},
		{http.MethodOptions, "/api/preferences?user=u_2", http.StatusOK},
		{"COPY", "/api/users/u2?user=u_other", http.StatusConflict},
	} {
		rec := serveHTTP(router, localTransferRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s code = %d want %d body = %s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}
	rec := serveHTTP(router, localTransferRequest(http.MethodGet, "/api/preferences?user=u_1", nil))
	if !strings.Contains(rec.Body.String(), "controller_conflict") {
		t.Fatalf("conflict body = %s", rec.Body.String())
	}
}

func TestTransferGuardConflictLeavesRecoveryPathOpen(t *testing.T) {
	guard := NewControllerTransferGuard()
	guard.BlockAccounts([]string{"u_1"})
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	router := guard.Middleware(next)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/preferences", http.StatusConflict},
		{http.MethodGet, "/api/preferences?user=u_1", http.StatusConflict},
		{http.MethodGet, "/api/control-plane/bindings", http.StatusOK},
	} {
		rec := serveHTTP(router, localTransferRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s code = %d want %d body = %s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	// 冲突态下的显式 takeover 必须能走到 transfer 服务（这里用假服务的 404 证明）。
	svc := &fakeTransferService{err: controlsync.ErrTransferNotFound}
	h := transferTestHandler(svc, nodeinfo.RoleController, guard, nil)
	rec := serveHTTP(h.Routes(), localTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(`{}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("transfer create code = %d want %d body = %s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "controller_conflict") {
		t.Fatalf("transfer create body = %s", rec.Body.String())
	}
}

func TestTransferGuardDemoteKeepsDataPlane(t *testing.T) {
	guard := NewControllerTransferGuard()
	guard.Demote("tr_1", "home", "inst-home")
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	router := guard.Middleware(next)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/control-plane/bindings", http.StatusConflict},
		{"/api/control-sync/head", http.StatusConflict},
		{"/api/dirs", http.StatusOK},
		{"/local/api/status", http.StatusOK},
	} {
		rec := serveHTTP(router, localTransferRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("GET %s code = %d want %d", tc.path, rec.Code, tc.want)
		}
	}
	rec := serveHTTP(router, localTransferRequest(http.MethodGet, "/api/control-plane/bindings", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["error"] != "controller_demoted" || body["controller_id"] != "home" || body["instance_id"] != "inst-home" {
		t.Fatalf("demote body = %s", rec.Body.String())
	}
}

func TestSnapshotRejectsBadBaseRev(t *testing.T) {
	req := localTransferRequest(http.MethodGet, "/api/control-sync/snapshot?base_rev=-1&role=edge&transfer_id=tr_1", nil)
	signQueryRequest(t, req, "sync-token", "worker-new")
	svc := &fakeTransferService{tr: controlsync.Transfer{
		ID: "tr_1", ToInstanceID: "worker-new", TargetRole: "edge", State: controlsync.TransferStandby,
	}}
	h := transferTestHandler(svc, nodeinfo.RoleController, nil, nil)
	if rec := serveHTTP(h.Routes(), req); rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body.String())
	}
}
