package profile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFileAt(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(t.TempDir())
}

func writeProfile(t *testing.T, store *Store, name, content string) {
	t.Helper()
	writeFileAt(t, store.ConfigPath(name), content, 0o600)
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

func TestResolveDefaultWhenNothingExists(t *testing.T) {
	store := newTestStore(t)
	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Name != DefaultName || sel.Source != SourceDefault || sel.Explicit {
		t.Fatalf("selection = %+v", sel)
	}
	if want := store.ConfigPath(DefaultName); sel.ConfigPath != want {
		t.Fatalf("config path = %q, want %q", sel.ConfigPath, want)
	}
}

func TestResolveExplicitAlwaysWinsAndWritesNoPointer(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "worker-a", `{"role":"worker"}`)
	if err := store.writeActive("worker-a"); err != nil {
		t.Fatal(err)
	}
	sel, err := store.Resolve("/etc/mindfs/custom.json")
	if err != nil {
		t.Fatal(err)
	}
	if !sel.Explicit || sel.Source != SourceExplicit || sel.Name != "" || sel.ConfigPath != "/etc/mindfs/custom.json" {
		t.Fatalf("selection = %+v", sel)
	}
	if got := mustRead(t, store.ActivePath()); strings.TrimSpace(got) != "worker-a" {
		t.Fatalf("explicit -config must not touch active-profile, got %q", got)
	}
}

func TestResolveActiveBeatsLegacy(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "edge-a", `{"role":"edge","control_sync":{"enabled":true}}`)
	if err := store.writeActive("edge-a"); err != nil {
		t.Fatal(err)
	}
	writeFileAt(t, filepath.Join(store.Root, ConfigFileName), `{"role":"worker"}`, 0o600)

	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Source != SourceActive || sel.Name != "edge-a" {
		t.Fatalf("selection = %+v", sel)
	}
	if want := store.ConfigPath("edge-a"); sel.ConfigPath != want {
		t.Fatalf("config path = %q, want %q", sel.ConfigPath, want)
	}
}

func TestResolveActiveInvalidName(t *testing.T) {
	store := newTestStore(t)
	writeFileAt(t, store.ActivePath(), "../../etc/passwd\n", 0o600)
	if _, err := store.Resolve(""); err == nil {
		t.Fatal("path traversal in active-profile must be rejected")
	}
}

func TestResolveMovesLegacyToDefaultProfile(t *testing.T) {
	store := newTestStore(t)
	legacy := filepath.Join(store.Root, ConfigFileName)
	writeFileAt(t, legacy, `{"role":"worker"}`, 0o640)

	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Source != SourceLegacy || sel.Name != DefaultName {
		t.Fatalf("selection = %+v", sel)
	}
	if want := store.ConfigPath(DefaultName); sel.ConfigPath != want {
		t.Fatalf("config path = %q, want %q", sel.ConfigPath, want)
	}
	if got := mustRead(t, store.ConfigPath(DefaultName)); got != `{"role":"worker"}` {
		t.Fatalf("migrated config = %q", got)
	}
	if got := strings.TrimSpace(mustRead(t, store.ActivePath())); got != DefaultName {
		t.Fatalf("active-profile = %q", got)
	}
	info, err := os.Stat(store.ConfigPath(DefaultName))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o640 {
		t.Fatalf("legacy permissions not preserved: %o", mode)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy config must be kept: %v", err)
	}
	// 不复制 token/密钥文件。
	if _, err := os.Stat(filepath.Join(store.Root, "control_sync.token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token file must not be copied, stat err = %v", err)
	}
}

func TestEnsureMigratedIsIdempotentAndNeverOverwrites(t *testing.T) {
	store := newTestStore(t)
	legacy := filepath.Join(store.Root, ConfigFileName)
	writeFileAt(t, legacy, `{"role":"worker"}`, 0o600)
	if err := store.EnsureMigrated(); err != nil {
		t.Fatal(err)
	}
	// 迁移后再改 default 配置，重复调用不得覆盖。
	writeProfile(t, store, DefaultName, `{"role":"edge","control_sync":{"enabled":true}}`)
	writeFileAt(t, legacy, `{"role":"controller"}`, 0o600)
	if err := store.EnsureMigrated(); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, store.ConfigPath(DefaultName)); !strings.Contains(got, `"edge"`) {
		t.Fatalf("EnsureMigrated overwrote profiles/default: %q", got)
	}
	if got := strings.TrimSpace(mustRead(t, store.ActivePath())); got != DefaultName {
		t.Fatalf("active-profile = %q", got)
	}
}

func TestEnsureMigratedDoesNotOverwriteExistingDefault(t *testing.T) {
	store := newTestStore(t)
	writeFileAt(t, filepath.Join(store.Root, ConfigFileName), `{"role":"worker"}`, 0o600)
	writeProfile(t, store, DefaultName, `{"role":"controller","node":{"name":"user-new"}}`)

	if err := store.EnsureMigrated(); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, store.ConfigPath(DefaultName))
	if !strings.Contains(got, "user-new") {
		t.Fatalf("user default was overwritten by legacy: %q", got)
	}
	if strings.Contains(got, `"worker"`) {
		t.Fatalf("legacy content leaked into existing default: %q", got)
	}
	if pointer := strings.TrimSpace(mustRead(t, store.ActivePath())); pointer != DefaultName {
		t.Fatalf("active-profile = %q, want default", pointer)
	}
	if _, err := os.Stat(filepath.Join(store.Root, ConfigFileName)); err != nil {
		t.Fatalf("legacy config must be kept: %v", err)
	}
}

func TestResolveRepeatedDoesNotReMigrate(t *testing.T) {
	store := newTestStore(t)
	writeFileAt(t, filepath.Join(store.Root, ConfigFileName), `{"role":"worker"}`, 0o600)
	if _, err := store.Resolve(""); err != nil {
		t.Fatal(err)
	}
	writeProfile(t, store, DefaultName, `{"role":"worker","addr":"127.0.0.1:9000"}`)
	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Source != SourceActive {
		t.Fatalf("second resolve source = %q, want active", sel.Source)
	}
	if got := mustRead(t, store.ConfigPath(DefaultName)); !strings.Contains(got, "127.0.0.1:9000") {
		t.Fatalf("second resolve re-migrated over the profile: %q", got)
	}
}

func TestValidateName(t *testing.T) {
	valid := []string{"default", "worker-1", "a", "0", "edge-a1"}
	for _, name := range valid {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) = %v, want nil", name, err)
		}
	}
	invalid := []string{"", " ", ".", "..", "A", "Worker", "-worker", "a/b", `a\b`, "a b", "a.b", strings.Repeat("a", 33)}
	for _, name := range invalid {
		if err := ValidateName(name); err == nil {
			t.Errorf("ValidateName(%q) = nil, want error", name)
		}
	}
}

func TestActivateWritesPointerAtomicallyAndRejectsMissing(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "worker-a", `{"role":"worker"}`)
	if err := store.Activate("worker-a"); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(mustRead(t, store.ActivePath())); got != "worker-a" {
		t.Fatalf("active-profile = %q", got)
	}
	entries, err := os.ReadDir(store.ProfilesDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Fatalf("leftover temp file %q", entry.Name())
		}
	}
	if err := store.Activate("missing"); err == nil {
		t.Fatal("activating a missing profile must fail")
	}
	if got := strings.TrimSpace(mustRead(t, store.ActivePath())); got != "worker-a" {
		t.Fatalf("failed activation changed pointer to %q", got)
	}
}

func TestActivateRejectsInvalidProfileAndKeepsPointer(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "good", `{"role":"worker"}`)
	writeProfile(t, store, "bad", `{"role":"nonsense"}`)
	if err := store.Activate("good"); err != nil {
		t.Fatal(err)
	}
	if err := store.Activate("bad"); err == nil {
		t.Fatal("invalid profile must not activate")
	}
	if got := strings.TrimSpace(mustRead(t, store.ActivePath())); got != "good" {
		t.Fatalf("pointer = %q, want good", got)
	}
}

func TestValidationMatrix(t *testing.T) {
	tests := []struct {
		name     string
		config   string
		paired   bool
		wantRole string
		wantErr  bool
		wantWarn int
	}{
		{name: "default controller", config: `{}`, wantRole: "controller"},
		{name: "explicit controller", config: `{"role":"controller"}`, wantRole: "controller"},
		{name: "legacy control", config: `{"role":"control"}`, wantRole: "controller"},
		{name: "worker", config: `{"role":"worker"}`, wantRole: "worker"},
		{name: "worker with disabled control_sync", config: `{"role":"worker","control_sync":{"enabled":false}}`, wantRole: "worker"},
		{name: "worker with enabled control_sync", config: `{"role":"worker","control_sync":{"enabled":true}}`, wantErr: true},
		{name: "edge pending pairing", config: `{"role":"edge","control_sync":{"enabled":true}}`, wantRole: "edge", wantWarn: 2},
		{name: "edge without control_sync", config: `{"role":"edge"}`, wantErr: true},
		{name: "edge with disabled control_sync", config: `{"role":"edge","control_sync":{"enabled":false}}`, wantErr: true},
		{name: "edge paired", config: `{"role":"edge","control_sync":{"enabled":true,"instance_id":"n1","primary_url":"https://p"}}`, wantRole: "edge"},
		{name: "edge paired missing primary", config: `{"role":"edge","control_sync":{"enabled":true,"instance_id":"n1"}}`, paired: true, wantErr: true},
		{name: "legacy control+edge", config: `{"role":"control","control_sync":{"role":"edge","enabled":true}}`, wantRole: "edge", wantWarn: 2},
		{name: "default role + edge control_sync", config: `{"control_sync":{"role":"edge","enabled":true}}`, wantRole: "edge", wantWarn: 2},
		{name: "explicit controller + edge control_sync", config: `{"role":"controller","control_sync":{"role":"edge","enabled":true}}`, wantErr: true},
		{name: "worker with enrollment relay", config: `{"role":"worker","enrollment":{"role":"worker","instance_id":"w1","controller_url":"https://c","relay":{"enabled":true,"token_file":"/tmp/t"}}}`, wantRole: "worker"},
		{name: "worker from enrollment role", config: `{"enrollment":{"role":"worker","instance_id":"w1","relay":{"token_file":"/tmp/t"}}}`, wantRole: "worker"},
		{name: "worker enrollment + enabled control_sync", config: `{"role":"worker","enrollment":{"role":"worker","relay":{"token_file":"/tmp/t"}},"control_sync":{"enabled":true}}`, wantErr: true},
		{name: "controller with enrollment relay", config: `{"role":"controller","enrollment":{"role":"controller","relay":{"token_file":"/tmp/t"}}}`, wantErr: true},
		{name: "edge enrollment relay without control_sync", config: `{"enrollment":{"role":"edge","instance_id":"e1","relay":{"token_file":"/tmp/t"}}}`, wantRole: "edge"},
		{name: "edge enrollment control_sync", config: `{"enrollment":{"role":"edge","control_sync":{"enabled":true}}}`, wantRole: "edge", wantWarn: 2},
		{name: "unknown role", config: `{"role":"nonsense"}`, wantErr: true},
		{name: "unknown control_sync role", config: `{"control_sync":{"role":"bogus"}}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ConfigFileName)
			writeFileAt(t, path, tt.config, 0o600)
			role, warnings, err := analyzeFile(path, tt.paired)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got role=%q warnings=%v", role, warnings)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if role != tt.wantRole {
				t.Fatalf("role = %q, want %q", role, tt.wantRole)
			}
			if len(warnings) != tt.wantWarn {
				t.Fatalf("warnings = %v, want %d", warnings, tt.wantWarn)
			}
		})
	}
}

func TestValidatePairedRequiresEdgeFields(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "edge-pending", `{"role":"edge","control_sync":{"enabled":true}}`)
	if err := store.Validate("edge-pending"); err != nil {
		t.Fatalf("lenient validate must accept pending edge: %v", err)
	}
	if err := store.ValidatePaired("edge-pending"); err == nil {
		t.Fatal("paired validate must reject missing instance_id/primary_url")
	}
}

func TestStateRollbackChainAThenB(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "a", `{"role":"worker"}`)
	writeProfile(t, store, "b", `{"role":"worker"}`)

	if err := store.Activate("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkGood("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Activate("b"); err != nil {
		t.Fatal(err)
	}
	state, err := store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.LastGoodProfile != "a" || state.PreviousGoodProfile != "a" {
		t.Fatalf("state after activating b = %+v", state)
	}

	// B 在激活后被改坏：启动解析必须回退到 A，而不是 B 自己。
	writeProfile(t, store, "b", `{"role":"nonsense"}`)
	boot, err := store.ResolveForBoot("")
	if err != nil {
		t.Fatal(err)
	}
	if boot.RolledBackFrom != "b" || boot.Name != "a" {
		t.Fatalf("boot selection = %+v", boot)
	}
	if got := strings.TrimSpace(mustRead(t, store.ActivePath())); got != "a" {
		t.Fatalf("active-profile after rollback = %q, want a", got)
	}
}

func TestRollbackTargetPrefersPreviousGood(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "a", `{"role":"worker"}`)
	writeProfile(t, store, "b", `{"role":"worker"}`)
	if err := store.Activate("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkGood("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Activate("b"); err != nil {
		t.Fatal(err)
	}
	if got := store.RollbackTarget("b"); got != "a" {
		t.Fatalf("RollbackTarget = %q, want a", got)
	}
	if got := store.RollbackTarget("a"); got != "" {
		t.Fatalf("failed target must not roll back to itself, got %q", got)
	}
}

func TestActivateKeepsPreviousGoodWhenReactivatingLastGood(t *testing.T) {
	store := newTestStore(t)
	for _, name := range []string{"a", "b"} {
		writeProfile(t, store, name, `{"role":"worker"}`)
	}
	// last_good=a 已经成立，previous_good=b 记录着上一次回退目标；重新激活 a
	// 不能把 previous_good 改写成 a 自己。
	if err := store.saveState(State{LastGoodProfile: "a", PreviousGoodProfile: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Activate("a"); err != nil {
		t.Fatal(err)
	}
	state, err := store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.PreviousGoodProfile != "b" {
		t.Fatalf("previous_good = %q, want b", state.PreviousGoodProfile)
	}
}

func TestBootAttemptGoodFailureAndPendingStale(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "a", `{"role":"worker"}`)
	if err := store.MarkBootAttempt("a"); err != nil {
		t.Fatal(err)
	}
	state, err := store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.PendingProfile != "a" || state.PendingAt == "" {
		t.Fatalf("state after boot attempt = %+v", state)
	}
	now := time.Now()
	if got := store.CheckPendingStale(now.Add(30*time.Second), 90*time.Second); got != "" {
		t.Fatalf("pending within grace must not be stale, got %q", got)
	}
	if got := store.CheckPendingStale(now.Add(2*time.Minute), 90*time.Second); got != "a" {
		t.Fatalf("pending past grace = %q, want a", got)
	}
	if err := store.MarkGood("a"); err != nil {
		t.Fatal(err)
	}
	state, _ = store.LoadState()
	if state.LastGoodProfile != "a" || state.PendingProfile != "" {
		t.Fatalf("state after MarkGood = %+v", state)
	}
	if err := store.MarkBootAttempt("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFailure("a", errors.New("boot failed")); err != nil {
		t.Fatal(err)
	}
	state, _ = store.LoadState()
	if state.LastError != "boot failed" || state.PendingProfile != "" {
		t.Fatalf("state after MarkFailure = %+v", state)
	}
}

func TestResolveForBootRollsBackMissingActiveConfig(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "a", `{"role":"worker"}`)
	if err := store.Activate("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkGood("a"); err != nil {
		t.Fatal(err)
	}
	// active 指针指向一个不存在的 profile（例如目录被手工删掉）。
	writeFileAt(t, store.ActivePath(), "ghost\n", 0o600)

	boot, err := store.ResolveForBoot("")
	if err != nil {
		t.Fatal(err)
	}
	if boot.RolledBackFrom != "ghost" || boot.Name != "a" {
		t.Fatalf("boot selection = %+v", boot)
	}
	if got := strings.TrimSpace(mustRead(t, store.ActivePath())); got != "a" {
		t.Fatalf("active-profile = %q, want a", got)
	}
}

func TestResolveForBootRollsBackInvalidActiveName(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "a", `{"role":"worker"}`)
	if err := store.Activate("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkGood("a"); err != nil {
		t.Fatal(err)
	}
	writeFileAt(t, store.ActivePath(), "../b\n", 0o600)

	boot, err := store.ResolveForBoot("")
	if err != nil {
		t.Fatal(err)
	}
	if boot.RolledBackFrom != "../b" || boot.Name != "a" {
		t.Fatalf("boot selection = %+v", boot)
	}
}

func TestResolveForBootReturnsOriginalErrorWithoutTarget(t *testing.T) {
	store := newTestStore(t)
	writeFileAt(t, store.ActivePath(), "../b\n", 0o600)
	if _, err := store.ResolveForBoot(""); err == nil {
		t.Fatal("no last good profile: must return the original resolve error")
	}
}

func TestListAndStatus(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "a", `{"role":"worker"}`)
	writeProfile(t, store, "edge", `{"role":"edge","control_sync":{"enabled":true}}`)
	if err := store.Activate("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkGood("a"); err != nil {
		t.Fatal(err)
	}
	list, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list len = %d, want 2 (%+v)", len(list), list)
	}
	byName := map[string]Profile{}
	for _, item := range list {
		byName[item.Name] = item
	}
	if !byName["a"].Active || !byName["a"].LastGood {
		t.Fatalf("a = %+v", byName["a"])
	}
	if !byName["edge"].Valid || len(byName["edge"].Warnings) == 0 {
		t.Fatalf("edge profile should be valid with pending-pairing warnings: %+v", byName["edge"])
	}

	status, err := store.Status("edge")
	if err != nil {
		t.Fatal(err)
	}
	if status.Profile.Role != "edge" || len(status.Profile.Warnings) == 0 {
		t.Fatalf("status = %+v", status)
	}
	if status.ActiveName != "a" {
		t.Fatalf("active name = %q", status.ActiveName)
	}
}

func TestStatusFallsBackToLegacyFile(t *testing.T) {
	store := newTestStore(t)
	writeFileAt(t, filepath.Join(store.Root, ConfigFileName), `{"role":"worker"}`, 0o600)
	status, err := store.Status("")
	if err != nil {
		t.Fatal(err)
	}
	if status.Profile.Name != DefaultName || status.Profile.Role != "worker" {
		t.Fatalf("status = %+v", status)
	}
}

// 迁移来的 legacy default 必须沿用 <config-dir> 下的共享 token/db 位置：
// 否则现有 edge 找不到 control_sync.token，controller 会生成新 token。
func TestLegacyDefaultKeepsRootRuntimeDirs(t *testing.T) {
	store := newTestStore(t)
	writeFileAt(t, filepath.Join(store.Root, ConfigFileName), `{"role":"worker"}`, 0o600)
	tokenPath := filepath.Join(store.Root, "control_sync.token")
	writeFileAt(t, tokenPath, "shared-token\n", 0o600)

	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Source != SourceLegacy {
		t.Fatalf("source = %q, want legacy", sel.Source)
	}
	if sel.TokenDir != store.Root || sel.StateDir != store.Root {
		t.Fatalf("legacy default runtime dirs = token %q state %q, want %q", sel.TokenDir, sel.StateDir, store.Root)
	}
	if got := mustRead(t, filepath.Join(sel.TokenDir, "control_sync.token")); strings.TrimSpace(got) != "shared-token" {
		t.Fatalf("token no longer readable at legacy location: %q", got)
	}

	// 迁移后 active-profile=default，但旧 config.json 仍在，运行时目录不能漂到 profiles/default。
	sel, err = store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Source != SourceActive || sel.TokenDir != store.Root || sel.StateDir != store.Root {
		t.Fatalf("migrated default selection = %+v", sel)
	}
}

func TestFreshDefaultUsesProfileRuntimeDirs(t *testing.T) {
	store := newTestStore(t)
	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.Source != SourceDefault {
		t.Fatalf("source = %q, want default", sel.Source)
	}
	want := store.ProfileDir(DefaultName)
	if sel.TokenDir != want || sel.StateDir != want {
		t.Fatalf("fresh default runtime dirs = token %q state %q, want %q", sel.TokenDir, sel.StateDir, want)
	}
}

func TestValidateDefaultFallsBackToLegacyBeforeMigration(t *testing.T) {
	store := newTestStore(t)
	writeFileAt(t, filepath.Join(store.Root, ConfigFileName), `{"role":"worker"}`, 0o600)
	if err := store.Validate(DefaultName); err != nil {
		t.Fatalf("validate legacy default before migration: %v", err)
	}
	// 校验不应产生迁移副作用。
	if _, err := os.Stat(store.ActivePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Validate must not migrate, stat active-profile err = %v", err)
	}
}

func TestExplicitSelectionRuntimeDirsFollowConfigPath(t *testing.T) {
	store := newTestStore(t)
	sel, err := store.Resolve(filepath.Join("/tmp", "custom", ConfigFileName))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join("/tmp", "custom")
	if sel.TokenDir != want || sel.StateDir != want || sel.Dir != want {
		t.Fatalf("explicit runtime dirs = %+v, want %q", sel, want)
	}
}
