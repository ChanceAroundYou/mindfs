package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

// localTransferRequest 把 RemoteAddr 设为回环：transfer 端点按机器/运维 API
// 放行回环调用，httptest 默认的 192.0.2.1 会被当成远端调用方。
func localTransferRequest(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.RemoteAddr = "127.0.0.1:45678"
	return req
}

type fakeTransferService struct {
	tr       controlsync.Transfer
	err      error
	targets  map[string]bool
	snapshot controlsync.ControlPlaneSnapshot
	aborted  bool

	onCreate  func(controlsync.Transfer)
	onReady   func(controlsync.Transfer)
	onCommit  func(controlsync.Transfer)
	onAbort   func(controlsync.Transfer)
	canTarget func(instanceID, role string) bool
}

func (f *fakeTransferService) Create(_ context.Context, req controlsync.TransferCreate) (controlsync.Transfer, error) {
	if f.err != nil {
		return controlsync.Transfer{}, f.err
	}
	f.tr = controlsync.Transfer{
		ID: "tr_test", State: controlsync.TransferQuiesce, AccountIDs: req.AccountIDs,
		FromControllerID: req.FromControllerID, FromInstanceID: req.FromInstanceID,
		ToControllerID: req.ToControllerID, ToInstanceID: req.ToInstanceID,
		Generation: 2,
	}
	if f.onCreate != nil {
		f.onCreate(f.tr)
	}
	return f.tr, nil
}
func (f *fakeTransferService) Get(context.Context, string) (controlsync.Transfer, error) {
	if f.err != nil {
		return controlsync.Transfer{}, f.err
	}
	return f.tr, nil
}
func (f *fakeTransferService) ListActive(context.Context) ([]controlsync.Transfer, error) {
	return []controlsync.Transfer{f.tr}, nil
}
func (f *fakeTransferService) Ready(context.Context, string) (controlsync.Transfer, error) {
	f.tr.State = controlsync.TransferStandby
	if f.onReady != nil {
		f.onReady(f.tr)
	}
	return f.tr, nil
}
func (f *fakeTransferService) Commit(context.Context, string) (controlsync.Transfer, error) {
	f.tr.State = controlsync.TransferDemote
	f.tr.CommittedAt = "2026-11-30T12:00:00Z"
	if f.onCommit != nil {
		f.onCommit(f.tr)
	}
	return f.tr, nil
}
func (f *fakeTransferService) Abort(context.Context, string, string) (controlsync.Transfer, error) {
	if f.tr.CommittedAt != "" {
		return controlsync.Transfer{}, controlsync.ErrTransferCommitted
	}
	f.aborted = true
	f.tr.State = controlsync.TransferAborted
	if f.onAbort != nil {
		f.onAbort(f.tr)
	}
	return f.tr, nil
}
func (f *fakeTransferService) CanTarget(_ context.Context, instanceID, role string) (bool, error) {
	if f.canTarget != nil {
		return f.canTarget(instanceID, role), nil
	}
	return instanceID != "" && (role == "worker" || role == "edge"), nil
}
func (f *fakeTransferService) MarkSnapshot(_ context.Context, _ string, rev int64) (controlsync.Transfer, error) {
	f.tr.State = controlsync.TransferSnapshot
	f.tr.SnapshotRev = rev
	return f.tr, nil
}
func (f *fakeTransferService) IsActiveTarget(_ context.Context, id string) bool { return f.targets[id] }
func (f *fakeTransferService) Snapshot(context.Context, *controlsync.Registry, int64) (controlsync.ControlPlaneSnapshot, error) {
	return f.snapshot, nil
}

type fakeRelayVerifier map[string]string

func (v fakeRelayVerifier) VerifyRelayToken(_ context.Context, instanceID, token string, _ time.Time) (controlsync.RelayToken, error) {
	want, ok := v[instanceID]
	if !ok || want != token {
		return controlsync.RelayToken{}, controlsync.ErrRelayTokenInvalid
	}
	return controlsync.RelayToken{InstanceID: instanceID, Role: "worker"}, nil
}

func transferTestHandler(svc ControllerTransferService, role nodeinfo.Role, guard *ControllerTransferGuard, relays RelayTokenVerifier) *HTTPHandler {
	return &HTTPHandler{
		AppContext:            &AppContext{},
		NodeRole:              role,
		NodeID:                "home",
		InstanceID:            "inst-home",
		ControllerID:          "home",
		ControlPlaneTransfers: svc,
		TransferGuard:         guard,
		RelayTokens:           relays,
		ControlSyncToken:      "sync-token",
	}
}

// signQueryRequest 给 GET 签名：签名载荷是规范化查询串，与 verifyRelaySignature 一致。
var signCounter uint64

func signQueryRequest(t *testing.T, req *http.Request, token, instanceID string) {
	t.Helper()
	q := req.URL.Query()
	q.Del("_")
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	nonce := fmt.Sprintf("%032x", atomic.AddUint64(&signCounter, 1))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(controlsync.SyncTimestampHeader, ts)
	req.Header.Set(controlsync.SyncNonceHeader, nonce)
	req.Header.Set(controlsync.SyncSignatureHeader, controlsync.SyncSignature(token, ts, nonce, []byte(q.Encode())))
	if instanceID != "" {
		req.Header.Set(controlsync.SyncInstanceHeader, instanceID)
	}
}

// remoteTransferRequest 模拟一个非回环调用方；httptest 默认地址虽不是回环，
// 显式写出来才能让认证测试的意图一眼可见。
func remoteTransferRequest(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.RemoteAddr = "192.0.2.10:45678"
	return req
}

// signSyncBodyRequest 给 control-sync token 签名：签名载荷是 POST 的原始 body
// （GET 传 nil），与 requireSyncToken 的校验口径一致。
func signSyncBodyRequest(t *testing.T, req *http.Request, token, instanceID string, body []byte) {
	t.Helper()
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)
	nonce := fmt.Sprintf("%032x", atomic.AddUint64(&signCounter, 1))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(controlsync.SyncTimestampHeader, ts)
	req.Header.Set(controlsync.SyncNonceHeader, nonce)
	req.Header.Set(controlsync.SyncSignatureHeader, controlsync.SyncSignature(token, ts, nonce, body))
	if instanceID != "" {
		req.Header.Set(controlsync.SyncInstanceHeader, instanceID)
	}
}

func TestTransferCallerAuthRequiresSyncToken(t *testing.T) {
	svc := &fakeTransferService{tr: controlsync.Transfer{ID: "tr_1"}}
	h := transferTestHandler(svc, nodeinfo.RoleController, NewControllerTransferGuard(), nil)
	router := h.Routes()
	create := `{"to_controller_id":"worker-new","to_instance_id":"worker-new","target_role":"worker","account_ids":["u_1"]}`

	for _, tc := range []struct {
		method, path string
		body         string
	}{
		{http.MethodPost, "/api/control-plane/transfer", create},
		{http.MethodPost, "/api/control-plane/transfer/tr_1/commit", ""},
		{http.MethodPost, "/api/control-plane/transfer/tr_1/abort", ""},
		{http.MethodGet, "/api/control-plane/transfer", ""},
	} {
		rec := serveHTTP(router, remoteTransferRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s code = %d want 401 body = %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	req := remoteTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(create))
	signSyncBodyRequest(t, req, "sync-token", "", []byte(create))
	if rec := serveHTTP(router, req); rec.Code != http.StatusCreated {
		t.Fatalf("signed create code = %d body = %s", rec.Code, rec.Body.String())
	}

	req = remoteTransferRequest(http.MethodGet, "/api/control-plane/transfer", nil)
	signSyncBodyRequest(t, req, "sync-token", "", nil)
	if rec := serveHTTP(router, req); rec.Code != http.StatusOK {
		t.Fatalf("signed list code = %d body = %s", rec.Code, rec.Body.String())
	}

	// 本机运维调用不需要 token。
	if rec := serveHTTP(router, localTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(create))); rec.Code != http.StatusCreated {
		t.Fatalf("loopback create code = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestTransferTargetRelayReadyAndAbort(t *testing.T) {
	svc := &fakeTransferService{tr: controlsync.Transfer{ID: "tr_1", ToInstanceID: "worker-new"}}
	relays := fakeRelayVerifier{"worker-new": "relay-token", "other-instance": "other-token"}
	h := transferTestHandler(svc, nodeinfo.RoleController, NewControllerTransferGuard(), relays)
	router := h.Routes()

	for _, path := range []string{
		"/api/control-plane/transfer/tr_1/ready",
		"/api/control-plane/transfer/tr_1/abort",
	} {
		req := remoteTransferRequest(http.MethodPost, path+"?role=worker", nil)
		signQueryRequest(t, req, "relay-token", "worker-new")
		if rec := serveHTTP(router, req); rec.Code != http.StatusOK {
			t.Errorf("target relay %s code = %d body = %s", path, rec.Code, rec.Body.String())
		}
	}

	for _, tc := range []struct{ path, token, instance string }{
		{"/api/control-plane/transfer/tr_1/ready", "other-token", "other-instance"},
		{"/api/control-plane/transfer/tr_1/abort", "other-token", "other-instance"},
		{"/api/control-plane/transfer/tr_1/commit", "relay-token", "worker-new"},
		{"/api/control-plane/transfer", "relay-token", "worker-new"},
	} {
		req := remoteTransferRequest(http.MethodPost, tc.path+"?role=worker", strings.NewReader(`{}`))
		signQueryRequest(t, req, tc.token, tc.instance)
		rec := serveHTTP(router, req)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Errorf("%s relay %s code = %d body = %s", tc.instance, tc.path, rec.Code, rec.Body.String())
		}
	}

	for _, path := range []string{
		"/api/control-plane/transfer/tr_1/ready",
		"/api/control-plane/transfer/tr_1/abort",
	} {
		if rec := serveHTTP(router, localTransferRequest(http.MethodPost, path, nil)); rec.Code != http.StatusOK {
			t.Errorf("loopback %s code = %d body = %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestTransferEndpointsRoleAndState(t *testing.T) {
	guard := NewControllerTransferGuard()
	svc := &fakeTransferService{}
	svc.onCreate = func(tr controlsync.Transfer) { guard.Freeze(tr.ID, tr.AccountIDs) }
	svc.onAbort = func(tr controlsync.Transfer) { guard.Unfreeze(tr.ID) }
	svc.onCommit = func(tr controlsync.Transfer) {
		guard.Unfreeze(tr.ID)
		guard.Demote(tr.ID, "home", "inst-home")
	}
	h := transferTestHandler(svc, nodeinfo.RoleController, guard, nil)
	router := h.Routes()
	create := `{"to_controller_id":"worker-new","to_instance_id":"worker-new","target_role":"worker","account_ids":["u_1"]}`

	worker := transferTestHandler(svc, nodeinfo.RoleWorker, guard, nil)
	if rec := serveHTTP(worker.Routes(), localTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(create))); rec.Code != http.StatusForbidden {
		t.Fatalf("worker create code = %d body = %s", rec.Code, rec.Body.String())
	}
	edge := transferTestHandler(svc, nodeinfo.RoleEdge, guard, nil)
	if rec := serveHTTP(edge.Routes(), localTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(create))); rec.Code != http.StatusForbidden {
		t.Fatalf("edge create code = %d body = %s", rec.Code, rec.Body.String())
	}
	// 非 controller 经代理到达的旧 claim 端点也必须 403（H2）。
	for name, nonController := range map[string]*HTTPHandler{"worker": worker, "edge": edge} {
		rec := serveHTTP(nonController.Routes(), localTransferRequest(http.MethodPost,
			"/api/control-plane/bindings/claim", strings.NewReader(`{"account_id":"u_1"}`)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s claim code = %d body = %s", name, rec.Code, rec.Body.String())
		}
	}

	rec := serveHTTP(router, localTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(create)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create code = %d body = %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["state"] != "quiesce" {
		t.Fatalf("create body = %s err = %v", rec.Body.String(), err)
	}
	if !guard.state().frozen {
		t.Fatal("create must freeze control plane writes")
	}
	// transfer 自己的路由在冻结期间仍可用。
	if rec = serveHTTP(router, localTransferRequest(http.MethodGet, "/api/control-plane/transfer/tr_test", nil)); rec.Code != http.StatusOK {
		t.Fatalf("transfer get code = %d body = %s", rec.Code, rec.Body.String())
	}
	if rec = serveHTTP(router, localTransferRequest(http.MethodPost, "/api/control-plane/transfer/tr_test/ready", nil)); rec.Code != http.StatusOK {
		t.Fatalf("ready code = %d body = %s", rec.Code, rec.Body.String())
	}
	if rec = serveHTTP(router, localTransferRequest(http.MethodPost, "/api/control-plane/transfer/tr_test/commit", nil)); rec.Code != http.StatusOK {
		t.Fatalf("commit code = %d body = %s", rec.Code, rec.Body.String())
	}
	if !guard.Demoted() {
		t.Fatal("commit must demote old controller")
	}
	if rec = serveHTTP(router, localTransferRequest(http.MethodGet, "/api/control-plane/transfer/tr_test", nil)); rec.Code != http.StatusOK {
		t.Fatalf("demoted get code = %d body = %s", rec.Code, rec.Body.String())
	}
	if rec = serveHTTP(router, localTransferRequest(http.MethodPost, "/api/control-plane/transfer/tr_test/commit", nil)); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "controller_demoted") {
		t.Fatalf("demoted write code = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestTransferEndpointErrorMapping(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{controlsync.ErrTransferTarget, http.StatusUnprocessableEntity},
		{controlsync.ErrTransferAccount, http.StatusUnprocessableEntity},
		{controlsync.ErrTransferTargetSelf, http.StatusUnprocessableEntity},
		{controlsync.ErrTransferConflict, http.StatusConflict},
		{controlsync.ErrTransferCommitted, http.StatusConflict},
		{controlsync.ErrTransferNotFound, http.StatusNotFound},
	}
	for _, tc := range cases {
		h := transferTestHandler(&fakeTransferService{err: tc.err}, nodeinfo.RoleController, nil, nil)
		rec := serveHTTP(h.Routes(), localTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(`{}`)))
		if rec.Code != tc.want {
			t.Errorf("err %v code = %d want %d", tc.err, rec.Code, tc.want)
		}
	}
}

func TestAbortUnfreezesBeforeCommitOnly(t *testing.T) {
	guard := NewControllerTransferGuard()
	svc := &fakeTransferService{}
	svc.onCreate = func(tr controlsync.Transfer) { guard.Freeze(tr.ID, tr.AccountIDs) }
	svc.onAbort = func(tr controlsync.Transfer) { guard.Unfreeze(tr.ID) }
	h := transferTestHandler(svc, nodeinfo.RoleController, guard, nil).Routes()
	create := `{"to_controller_id":"worker-new","to_instance_id":"worker-new","target_role":"worker","account_ids":["u_1"]}`
	if rec := serveHTTP(h, localTransferRequest(http.MethodPost, "/api/control-plane/transfer", strings.NewReader(create))); rec.Code != http.StatusCreated {
		t.Fatalf("create code = %d", rec.Code)
	}
	if rec := serveHTTP(h, localTransferRequest(http.MethodPost, "/api/control-plane/transfer/tr_test/abort", nil)); rec.Code != http.StatusOK {
		t.Fatalf("abort code = %d body = %s", rec.Code, rec.Body.String())
	}
	if guard.state().frozen {
		t.Fatal("abort must unfreeze")
	}
	svc.tr.CommittedAt = "2026-11-30T12:00:00Z"
	if rec := serveHTTP(h, localTransferRequest(http.MethodPost, "/api/control-plane/transfer/tr_test/abort", nil)); rec.Code != http.StatusConflict {
		t.Fatalf("abort after commit code = %d body = %s", rec.Code, rec.Body.String())
	}
}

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

func TestTransferGetAllowsTargetCredentials(t *testing.T) {
	svc := &fakeTransferService{tr: controlsync.Transfer{ID: "tr_1", ToInstanceID: "worker-new"}}
	relays := fakeRelayVerifier{"worker-new": "relay-token"}

	edge := transferTestHandler(svc, nodeinfo.RoleEdge, NewControllerTransferGuard(), nil).Routes()
	req := remoteTransferRequest(http.MethodGet, "/api/control-plane/transfer/tr_1?role=edge", nil)
	signSyncBodyRequest(t, req, "sync-token", "worker-new", nil)
	if rec := serveHTTP(edge, req); rec.Code != http.StatusOK {
		t.Fatalf("edge sync token get code = %d body = %s", rec.Code, rec.Body.String())
	}
	req = remoteTransferRequest(http.MethodGet, "/api/control-plane/transfer/tr_1?role=edge", nil)
	signSyncBodyRequest(t, req, "sync-token", "other-instance", nil)
	if rec := serveHTTP(edge, req); rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong instance sync get code = %d body = %s", rec.Code, rec.Body.String())
	}

	worker := transferTestHandler(svc, nodeinfo.RoleWorker, NewControllerTransferGuard(), relays).Routes()
	req = remoteTransferRequest(http.MethodGet, "/api/control-plane/transfer/tr_1?role=worker", nil)
	signQueryRequest(t, req, "relay-token", "worker-new")
	if rec := serveHTTP(worker, req); rec.Code != http.StatusOK {
		t.Fatalf("worker relay get code = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestTransferBrowserWriteRequiresSameOrigin(t *testing.T) {
	body := `{"to_controller_id":"fn","to_instance_id":"fn-inst","target_role":"worker","account_ids":["u1"]}`
	for _, tc := range []struct {
		name   string
		origin string
		code   int
	}{
		{name: "same origin", origin: "https://home.example", code: http.StatusCreated},
		{name: "cross site", origin: "https://evil.example", code: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &fakeTransferService{}
			h := transferTestHandler(svc, nodeinfo.RoleController, NewControllerTransferGuard(), nil)
			req := remoteTransferRequest(http.MethodPost, "http://home.example/api/control-plane/transfer", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", tc.origin)
			rr := httptest.NewRecorder()
			h.handleControlPlaneTransferCreate(rr, req)
			if rr.Code != tc.code {
				t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestTransferListAllowsTargetRelayAndFilters(t *testing.T) {
	svc := &fakeTransferService{tr: controlsync.Transfer{
		ID: "tr_fn", ToInstanceID: "fn-inst", TargetRole: "worker", State: controlsync.TransferStandby,
	}}
	relays := fakeRelayVerifier{"fn-inst": "relay-token"}
	h := transferTestHandler(svc, nodeinfo.RoleController, NewControllerTransferGuard(), relays)

	req := remoteTransferRequest(http.MethodGet, "http://home.example/api/control-plane/transfer?instance_id=fn-inst&role=worker", nil)
	signQueryRequest(t, req, "relay-token", "fn-inst")
	rr := httptest.NewRecorder()
	h.handleControlPlaneTransferList(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var payload struct {
		Transfers []controlsync.Transfer `json:"transfers"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Transfers) != 1 || payload.Transfers[0].ID != "tr_fn" {
		t.Fatalf("transfers = %+v", payload.Transfers)
	}

	wrong := remoteTransferRequest(http.MethodGet, "http://home.example/api/control-plane/transfer?instance_id=other-inst&role=worker", nil)
	signQueryRequest(t, wrong, "relay-token", "fn-inst")
	rr = httptest.NewRecorder()
	h.handleControlPlaneTransferList(rr, wrong)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong instance status = %d, body = %s", rr.Code, rr.Body.String())
	}
}
