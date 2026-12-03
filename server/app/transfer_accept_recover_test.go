package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

func stageTransferForTest(t *testing.T, admin *localAdmin, tr controlsync.Transfer, snap controlsync.ControlPlaneSnapshot, decision string) *transferManifest {
	t.Helper()
	profileName := transferProfileName(tr.ToControllerID, tr.ToInstanceID)
	stage := filepath.Join(admin.store.ProfileDir(profileName), transferStageDirName)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	snapRaw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := transferControllerConfig(admin.currentConfig(), tr.ToControllerID, tr.ToInstanceID,
		filepath.Join(admin.store.ProfileDir(profileName), "control_sync.token"))
	if err != nil {
		t.Fatal(err)
	}
	for name, payload := range map[string][]byte{
		transferSnapshotFile: snapRaw,
		transferConfigFile:   cfg,
		transferTokenFile:    []byte(transferTestToken + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(stage, name), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := &transferManifest{
		Version: 1, TransferID: tr.ID, Profile: profileName,
		ControllerID: tr.ToControllerID, InstanceID: tr.ToInstanceID, TargetRole: tr.TargetRole,
		ControllerURL: "", SnapshotHash: snap.SnapshotHash, Generation: tr.Generation, HeadRev: snap.HeadRev,
		Staged: true, Decision: decision,
	}
	if err := writeTransferManifest(transferManifestPathFor(admin.store), manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestRecoverTransferAppliesCommittedStaging(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	stageTransferForTest(t, admin, tr, snap, transferDecisionCommitted)
	changed, err := RecoverTransfer(context.Background(), admin.store.Root)
	if err != nil || !changed {
		t.Fatalf("RecoverTransfer: changed=%v err=%v", changed, err)
	}
	sel, err := admin.store.ResolveForRead("")
	if err != nil || sel.Name != transferProfileName(tr.ToControllerID, tr.ToInstanceID) {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
	if _, err := os.Stat(transferManifestPathFor(admin.store)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest left after recovery: %v", err)
	}
}

// H2: 进程在写 decision 之前崩溃，启动时必须用当前激活 profile 的凭据查询旧主控，
// 确认 commit 后继续导入并激活；active / 不可达都不得改变身份。
func TestRecoverTransferUndecidedCommittedQueriesController(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	committed := tr
	committed.State = controlsync.TransferCommit
	fake, srv := newTransferFake(t, committed, snap, transferTestToken, "")
	m := stageTransferForTest(t, admin, tr, snap, "")
	m.ControllerURL = srv.URL
	if err := writeTransferManifest(transferManifestPathFor(admin.store), m); err != nil {
		t.Fatal(err)
	}
	changed, err := RecoverTransfer(context.Background(), admin.store.Root)
	if err != nil || !changed {
		t.Fatalf("RecoverTransfer: changed=%v err=%v", changed, err)
	}
	if fake.gets != 1 {
		t.Fatalf("controller GET calls = %d", fake.gets)
	}
	sel, err := admin.store.ResolveForRead("")
	if err != nil || sel.Name != m.Profile {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
}

func TestRecoverTransferUndecidedActiveKeepsIdentity(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	_, srv := newTransferFake(t, tr, snap, transferTestToken, "")
	m := stageTransferForTest(t, admin, tr, snap, "")
	m.ControllerURL = srv.URL
	if err := writeTransferManifest(transferManifestPathFor(admin.store), m); err != nil {
		t.Fatal(err)
	}
	changed, err := RecoverTransfer(context.Background(), admin.store.Root)
	if err != nil || changed {
		t.Fatalf("RecoverTransfer: changed=%v err=%v", changed, err)
	}
	sel, err := admin.store.ResolveForRead("")
	if err != nil || sel.Name != "old" {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
	if _, err := os.Stat(transferManifestPathFor(admin.store)); err != nil {
		t.Fatalf("manifest lost while transfer is active: %v", err)
	}
}

func TestRecoverTransferUndecidedUnreachableKeepsIdentity(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	m := stageTransferForTest(t, admin, tr, snap, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	m.ControllerURL = srv.URL
	if err := writeTransferManifest(transferManifestPathFor(admin.store), m); err != nil {
		t.Fatal(err)
	}
	srv.Close() // controller 不可达
	changed, err := RecoverTransfer(context.Background(), admin.store.Root)
	if err != nil || changed {
		t.Fatalf("RecoverTransfer: changed=%v err=%v", changed, err)
	}
	sel, err := admin.store.ResolveForRead("")
	if err != nil || sel.Name != "old" {
		t.Fatalf("active profile = %q, err = %v", sel.Name, err)
	}
}

// M1: config 已落盘但 token 在崩溃窗口里缺失时，apply 必须补齐 token，
// 不能把一份没有凭据的 controller profile 标成成功。
func TestApplyCommittedRepairsMissingToken(t *testing.T) {
	admin, tr, snap := transferTestFixture(t, nodeinfo.RoleWorker, "", false)
	stageTransferForTest(t, admin, tr, snap, transferDecisionCommitted)
	profileName := transferProfileName(tr.ToControllerID, tr.ToInstanceID)
	tokenPath := filepath.Join(admin.store.ProfileDir(profileName), "control_sync.token")
	stage := filepath.Join(admin.store.ProfileDir(profileName), transferStageDirName)
	cfg, err := os.ReadFile(filepath.Join(stage, transferConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(admin.store.ConfigPath(profileName), cfg); err != nil {
		t.Fatal(err)
	}
	m, err := readTransferManifest(transferManifestPathFor(admin.store))
	if err != nil {
		t.Fatal(err)
	}
	if err := (&localAdmin{store: admin.store}).applyCommitted(context.Background(), m); err != nil {
		t.Fatalf("applyCommitted: %v", err)
	}
	installed, err := os.ReadFile(tokenPath)
	if err != nil || strings.TrimSpace(string(installed)) != transferTestToken {
		t.Fatalf("repaired token = %q, err = %v", installed, err)
	}
	info, err := os.Stat(tokenPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token mode = %v, err = %v", info.Mode(), err)
	}
}

func TestTransferHTTPRejectsOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 200))
	}))
	defer srv.Close()
	_, err := (&localAdmin{}).transferHTTP(context.Background(), http.MethodGet, srv.URL, "/snapshot",
		transferCredential{token: "t", instance: "i"}, nil, false, 64)
	if !errors.Is(err, api.ErrLocalTransferInvalid) || !strings.Contains(err.Error(), "exceeds 64 bytes") {
		t.Fatalf("oversized body err = %v", err)
	}
}

func TestTransferAddrWarningOnWildcardSource(t *testing.T) {
	for _, tc := range []struct {
		addr, want string
	}{
		{addr: `{"addr":"0.0.0.0:7331"}`, want: "all interfaces"},
		{addr: `{"addr":"127.0.0.1:7331"}`},
		{addr: `{}`},
	} {
		got := transferAddrWarning([]byte(tc.addr))
		if tc.want == "" && got != "" {
			t.Fatalf("addr %s warning = %q", tc.addr, got)
		}
		if tc.want != "" && !strings.Contains(got, tc.want) {
			t.Fatalf("addr %s warning = %q", tc.addr, got)
		}
	}
}
