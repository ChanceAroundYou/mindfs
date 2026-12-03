package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

const (
	transferTestToken   = "relay-secret"
	transferTestLegacy  = "legacy-control-secret"
	transferTestCtrlID  = "new-controller"
	transferTestInst    = "successor-1"
	transferTestAccount = "u1"
)

type transferFake struct {
	mu                sync.Mutex
	tr                controlsync.Transfer
	snap              controlsync.ControlPlaneSnapshot
	issued            string
	stateAfterReady   controlsync.TransferState
	getFailAfterReady int
	ready             int
	aborted           int
	gets              int
	cache             *controlsync.NonceCache
}

func newTransferFake(t *testing.T, tr controlsync.Transfer, snap controlsync.ControlPlaneSnapshot, issued string, after controlsync.TransferState) (*transferFake, *httptest.Server) {
	t.Helper()
	f := &transferFake{
		tr: tr, snap: snap, issued: issued, stateAfterReady: after,
		cache: controlsync.NewNonceCache(controlsync.SyncNonceTTL),
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *transferFake) serve(w http.ResponseWriter, r *http.Request) {
	cred := transferCredential{token: transferTestToken, instance: transferTestInst, role: string(nodeinfo.RoleWorker)}
	if strings.Contains(r.URL.Path, "legacy") {
		cred = transferCredential{token: transferTestLegacy, instance: transferTestInst, role: string(nodeinfo.RoleEdge), legacy: true}
	}
	signQuery := !cred.legacy || strings.Contains(r.URL.Path, "snapshot")
	payload := []byte(r.URL.RawQuery)
	if !signQuery && r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		payload = body
	}
	if r.Header.Get(controlsync.SyncInstanceHeader) != cred.instance {
		http.Error(w, "bad instance", http.StatusForbidden)
		return
	}
	if err := controlsync.VerifySyncRequest(r, payload, controlsync.SyncVerifyOptions{Token: cred.token, Nonces: f.cache}); err != nil {
		http.Error(w, "bad signature", http.StatusForbidden)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.HasSuffix(r.URL.Path, "/api/control-plane/transfer"):
		_ = json.NewEncoder(w).Encode(map[string]any{"transfers": []controlsync.Transfer{f.tr}})
	case strings.Contains(r.URL.Path, "snapshot"):
		resp := map[string]any{
			"schema_version": f.snap.SchemaVersion,
			"generation":     f.snap.Generation,
			"base_rev":       f.snap.BaseRev,
			"head_rev":       f.snap.HeadRev,
			"domains":        f.snap.Domains,
			"users":          f.snap.Users,
			"bindings":       f.snap.Bindings,
			"snapshot_hash":  f.snap.SnapshotHash,
		}
		if f.issued != "" {
			resp["control_sync_token"] = f.issued
		}
		_ = json.NewEncoder(w).Encode(resp)
	case strings.HasSuffix(r.URL.Path, "/ready"):
		f.ready++
		if f.stateAfterReady != "" {
			f.tr.State = f.stateAfterReady
		}
		_ = json.NewEncoder(w).Encode(f.tr)
	case strings.HasSuffix(r.URL.Path, "/abort"):
		f.aborted++
		if isCommittedTransfer(f.tr.State) {
			http.Error(w, "already committed", http.StatusConflict)
			return
		}
		f.tr.State = controlsync.TransferAborted
		_ = json.NewEncoder(w).Encode(f.tr)
	case strings.HasSuffix(r.URL.Path, "/"+transferTestID):
		f.gets++
		if f.ready > 0 && f.getFailAfterReady > 0 {
			f.getFailAfterReady--
			http.Error(w, "transient", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(f.tr)
	default:
		http.NotFound(w, r)
	}
}

const transferTestID = "tr_test0000000000000000001"

func transferTestFixture(t *testing.T, role nodeinfo.Role, sourceURL string, legacy bool) (*localAdmin, controlsync.Transfer, controlsync.ControlPlaneSnapshot) {
	t.Helper()
	configDir := t.TempDir()
	store := profile.NewStore(configDir)
	token := transferTestToken
	if legacy {
		token = transferTestLegacy
	}
	configPath := store.ConfigPath("old")
	if legacy {
		cfg := `{"role":"edge","control_sync":{"enabled":true,"role":"edge","instance_id":"` + transferTestInst + `","primary_url":"http://127.0.0.1:1","token_file":"` + filepath.Join(store.ProfileDir("old"), "control_sync.token") + `"}}`
		if err := store.Install("old", []byte(cfg), []byte(token+"\n")); err != nil {
			t.Fatal(err)
		}
	} else {
		cfg := `{"role":"worker","enrollment":{"instance_id":"` + transferTestInst + `","relay":{"enabled":true,"token_file":"` + filepath.Join(store.ProfileDir("old"), "control_sync.token") + `"}}}`
		if err := store.Install("old", []byte(cfg), []byte(token+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Activate("old"); err != nil {
		t.Fatal(err)
	}
	opts := StartOptions{}
	if legacy {
		opts.ControlSync = &ControlSyncOptions{Token: token, InstanceID: transferTestInst, PrimaryURL: sourceURL}
	} else {
		opts.Relay = &RelayOptions{Token: token, InstanceID: transferTestInst}
	}
	admin := &localAdmin{
		store:   store,
		profile: profile.Selection{Name: "old", ConfigPath: configPath, StateDir: configDir},
		role:    role,
		opts:    opts,
		restartSelf: func() (string, error) {
			return "user", nil
		},
	}
	tr := controlsync.Transfer{
		ID:               transferTestID,
		FromControllerID: "old-controller", FromInstanceID: "old-instance",
		ToControllerID: transferTestCtrlID, ToInstanceID: transferTestInst,
		TargetRole: string(role), AccountIDs: []string{transferTestAccount},
		Generation: 7, SnapshotRev: 3, State: controlsync.TransferStandby,
	}
	rec := controlsync.Record{
		Domain: "preferences", Key: transferTestAccount, Hash: "sha256:test",
		Rev: 3, Origin: "old-instance", Payload: json.RawMessage(`{"theme":"dark"}`),
	}
	snap := controlsync.ControlPlaneSnapshot{
		SchemaVersion: controlsync.SyncSchemaVersion,
		Generation:    7, BaseRev: 0, HeadRev: 3,
		Domains: map[string][]controlsync.Record{"preferences": {rec}},
		Bindings: []controlsync.Binding{{
			AccountID: transferTestAccount, ControllerID: "old-controller",
			ControllerInstanceID: "old-instance", Generation: 7,
			LeaseExpiresAt: time.Now().Add(time.Hour), UpdatedAt: time.Now(),
		}},
	}
	hash, err := controlsync.SnapshotHash(snap)
	if err != nil {
		t.Fatal(err)
	}
	snap.SnapshotHash = hash
	return admin, tr, snap
}

func TestTransferPollerAcceptsTransferTargetingSelf(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	fake, srv := newTransferFake(t, tr, snap, transferTestToken, controlsync.TransferCommit)
	admin.opts.Relay.PrimaryURL = srv.URL
	cred, err := admin.transferCredential()
	if err != nil {
		t.Fatal(err)
	}

	pollTransferForSelf(context.Background(), admin, srv.URL, cred)

	fake.mu.Lock()
	ready := fake.ready
	fake.mu.Unlock()
	if ready != 1 {
		t.Fatalf("poller did not accept: ready=%d", ready)
	}
	sel, err := admin.store.ResolveForRead("")
	if err != nil || sel.Name == "old" {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
	cfg, err := os.ReadFile(admin.store.ConfigPath(sel.Name))
	if err != nil || !strings.Contains(string(cfg), `"role": "controller"`) {
		t.Fatalf("installed config = %s, err = %v", cfg, err)
	}
}

func TestAcceptTransferWorkerRelayCommitsAndActivates(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	fake, srv := newTransferFake(t, tr, snap, transferTestToken, controlsync.TransferCommit)
	result, err := admin.AcceptTransfer(context.Background(), api.LocalTransferAcceptRequest{
		ControllerURL: srv.URL, TransferID: transferTestID, WaitSeconds: 2,
	})
	if err != nil {
		t.Fatalf("AcceptTransfer: %v", err)
	}
	if !result.Restarting || result.State != "commit" || result.Profile == "" {
		t.Fatalf("unexpected result: %+v", result)
	}
	fake.mu.Lock()
	ready, aborted := fake.ready, fake.aborted
	fake.mu.Unlock()
	if ready != 1 || aborted != 0 {
		t.Fatalf("ready=%d abort=%d", ready, aborted)
	}

	sel, err := admin.store.ResolveForRead("")
	if err != nil || sel.Name != result.Profile {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
	if _, err := os.Stat(filepath.Join(admin.store.ProfileDir(result.Profile), "control_sync.db")); err != nil {
		t.Fatalf("imported db missing: %v", err)
	}
	installed, err := os.ReadFile(filepath.Join(admin.store.ProfileDir(result.Profile), "control_sync.token"))
	if err != nil || strings.TrimSpace(string(installed)) != transferTestToken {
		t.Fatalf("installed token = %q, err = %v", installed, err)
	}
	cfg, err := os.ReadFile(admin.store.ConfigPath(result.Profile))
	if err != nil || !strings.Contains(string(cfg), `"role": "controller"`) {
		t.Fatalf("installed config = %s, err = %v", cfg, err)
	}
	if _, err := os.Stat(transferManifestPathFor(admin.store)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest left after success: %v", err)
	}
	db, err := controlsync.Open(filepath.Join(admin.store.ProfileDir(result.Profile), "control_sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bindings, err := db.ListBindings(context.Background())
	if err != nil || len(bindings) != 1 || bindings[0].ControllerInstanceID != transferTestInst {
		t.Fatalf("bindings = %+v, err = %v", bindings, err)
	}
}

func TestAcceptTransferLegacyEdgeDoesNotReceiveSnapshotToken(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleEdge, "", true)
	// legacy 路径的 GET transfer/ready 用 body 签名；fake 通过 URL 里的 legacy 标记识别。
	fake, srv := newTransferFake(t, tr, snap, "", controlsync.TransferCommit)
	result, err := admin.AcceptTransfer(context.Background(), api.LocalTransferAcceptRequest{
		ControllerURL: srv.URL + "/legacy", TransferID: transferTestID, WaitSeconds: 2,
	})
	if err != nil {
		t.Fatalf("AcceptTransfer: %v", err)
	}
	if fake.ready != 1 {
		t.Fatalf("ready = %d", fake.ready)
	}
	installed, err := os.ReadFile(filepath.Join(admin.store.ProfileDir(result.Profile), "control_sync.token"))
	if err != nil || strings.TrimSpace(string(installed)) != transferTestLegacy {
		t.Fatalf("installed token = %q, err = %v", installed, err)
	}
}

func TestAcceptTransferAbortLeavesIdentityUntouched(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	_, srv := newTransferFake(t, tr, snap, transferTestToken, controlsync.TransferAborted)
	result, err := admin.AcceptTransfer(context.Background(), api.LocalTransferAcceptRequest{
		ControllerURL: srv.URL, TransferID: transferTestID, WaitSeconds: 2,
	})
	if err != nil {
		t.Fatalf("AcceptTransfer: %v", err)
	}
	if result.State != string(controlsync.TransferAborted) {
		t.Fatalf("state = %q", result.State)
	}
	if sel, err := admin.store.ResolveForRead(""); err != nil || sel.Name != "old" {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
	if _, err := os.Stat(transferManifestPathFor(admin.store)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest left after abort: %v", err)
	}
}

func TestAcceptTransferConfirmedAbortKeepsIdentity(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	fake, srv := newTransferFake(t, tr, snap, transferTestToken, "")
	result, err := admin.AcceptTransfer(context.Background(), api.LocalTransferAcceptRequest{
		ControllerURL: srv.URL, TransferID: transferTestID, WaitSeconds: 1,
	})
	if err != nil {
		t.Fatalf("AcceptTransfer: %v", err)
	}
	fake.mu.Lock()
	aborted := fake.aborted
	fake.mu.Unlock()
	if aborted != 1 || result.State != string(controlsync.TransferAborted) {
		t.Fatalf("abort calls = %d result = %+v", aborted, result)
	}
	if sel, err := admin.store.ResolveForRead(""); err != nil || sel.Name != "old" {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
	if _, err := os.Stat(transferManifestPathFor(admin.store)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest left after confirmed abort: %v", err)
	}
}

// H1: commit 之后旧主控 GET 连续失败，abort 会被 409 拒绝。此时必须保留
// staging/manifest 并返回可重试错误，否则继任者既没导入快照也回不去。
func TestAcceptTransferUnknownStateKeepsStagingAfterCommit(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	fake, srv := newTransferFake(t, tr, snap, transferTestToken, controlsync.TransferCommit)
	fake.getFailAfterReady = 999
	_, err := admin.AcceptTransfer(context.Background(), api.LocalTransferAcceptRequest{
		ControllerURL: srv.URL, TransferID: transferTestID, WaitSeconds: 2,
	})
	if !errors.Is(err, api.ErrLocalTransferRetryable) {
		t.Fatalf("err = %v, want ErrLocalTransferRetryable", err)
	}
	fake.mu.Lock()
	aborted, gets := fake.aborted, fake.gets
	fake.mu.Unlock()
	if aborted != 1 || gets < 4 {
		t.Fatalf("abort calls = %d gets = %d", aborted, gets)
	}
	if sel, err := admin.store.ResolveForRead(""); err != nil || sel.Name != "old" {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
	m, err := readTransferManifest(transferManifestPathFor(admin.store))
	if err != nil || m == nil || m.Staged != true || m.TransferID != transferTestID {
		t.Fatalf("manifest = %+v, err = %v", m, err)
	}
	stage := filepath.Join(admin.store.ProfileDir(m.Profile), transferStageDirName)
	if _, err := os.Stat(filepath.Join(stage, transferSnapshotFile)); err != nil {
		t.Fatalf("staged snapshot removed: %v", err)
	}
}

func TestAcceptTransferRejectsExplicitConfigAndWrongRole(t *testing.T) {
	admin, _, _ := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	admin.profile.Explicit = true
	_, err := admin.AcceptTransfer(context.Background(), api.LocalTransferAcceptRequest{
		ControllerURL: "http://127.0.0.1:1", TransferID: transferTestID,
	})
	if !errors.Is(err, api.ErrLocalTransferBusy) {
		t.Fatalf("explicit config error = %v", err)
	}
	admin.profile.Explicit = false
	admin.role = nodeinfo.RoleController
	_, err = admin.AcceptTransfer(context.Background(), api.LocalTransferAcceptRequest{
		ControllerURL: "http://127.0.0.1:1", TransferID: transferTestID,
	})
	if !errors.Is(err, api.ErrLocalTransferBusy) {
		t.Fatalf("controller role error = %v", err)
	}
}
