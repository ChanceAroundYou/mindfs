package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/internal/profile"
)

// profileBootFixture 造一份「a 是 last good、b 是 active 且 pending 已超时」的状态。
func profileBootFixture(t *testing.T, corruptActive bool) (root string, statePath, activePath string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "mindfs")
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(root))
	for name, body := range map[string]string{
		"a": `{"role":"controller"}`,
		"b": `{"role":"worker"}`,
	} {
		dir := filepath.Join(root, "profiles", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if corruptActive {
		if err := os.WriteFile(filepath.Join(root, "profiles", "b", "config.json"), []byte(`{not json`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	activePath = filepath.Join(root, "active-profile")
	if err := os.WriteFile(activePath, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	statePath = filepath.Join(root, "profiles", ".state.json")
	state := `{"last_good_profile":"a","last_good_at":"2026-01-01T00:00:00Z","pending_profile":"b","pending_at":"` +
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `","last_error":"earlier failure"}`
	if err := os.WriteFile(statePath, []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, statePath, activePath
}

func readFixtureFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func readFixtureState(t *testing.T, path string) profile.State {
	t.Helper()
	store := profile.NewStore(filepath.Dir(filepath.Dir(path)))
	state, err := store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// 主入口的分支顺序也是契约的一部分：所有早退命令和服务复用分支都必须在
// boot 调用之前；否则 --version / -status 之类又会写 pending。
func TestMainDefersBootUntilServiceStart(t *testing.T) {
	src, err := os.ReadFile("mindfs.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	readPos := strings.Index(text, "loadStartupConfigReadOnly(")
	bootPos := strings.Index(text, "loadStartupConfigWithProfile(")
	reusePos := strings.Index(text, "serverRunning(cmdAddr, cmdTLS)")
	if readPos < 0 || bootPos < 0 || reusePos < 0 || readPos >= bootPos || reusePos >= bootPos {
		t.Fatalf("boot must come after pure read and server reuse: read=%d reuse=%d boot=%d", readPos, reusePos, bootPos)
	}
	for _, early := range []string{
		"if *versionFlag",
		"if strings.TrimSpace(*taskNumber)",
		"if *uninstallFlag",
		"if *updateFlag",
		"if *statusFlag",
		"if *stop {",
		"if *remove {",
		"desktopMode := desktopEntry(",
	} {
		pos := strings.Index(text, early)
		if pos < readPos || pos >= bootPos {
			t.Fatalf("early exit %q at %d is outside pure-read/boot window [%d,%d)", early, pos, readPos, bootPos)
		}
	}
}

// 只读命令（--version/-status/-update/-stop/-task/...）：即便 active profile 已损坏、
// pending 早已超时，也不许 CheckPendingStale / Rollback / MarkFailure。
func TestReadOnlyStartupConfigHasNoProfileSideEffects(t *testing.T) {
	_, statePath, activePath := profileBootFixture(t, true)
	stateBefore := readFixtureFile(t, statePath)
	activeBefore := readFixtureFile(t, activePath)

	for i := 0; i < 3; i++ {
		_, _, err := loadStartupConfigReadOnly("")
		if err == nil {
			t.Fatal("损坏的 active 配置应当报错")
		}
		if got := readFixtureFile(t, statePath); got != stateBefore {
			t.Fatalf("第 %d 次纯读改写了 .state.json:\nbefore=%s\nafter=%s", i+1, stateBefore, got)
		}
		if got := readFixtureFile(t, activePath); got != activeBefore {
			t.Fatalf("第 %d 次纯读改写了 active-profile: %q", i+1, got)
		}
	}

	// 恢复可解析配置后仍然不碰状态（pending 依旧超时）。
	if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), "b", "config.json"), []byte(`{"role":"worker"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadStartupConfigReadOnly(""); err != nil {
		t.Fatalf("合法配置的纯读不该失败: %v", err)
	}
	if got := readFixtureFile(t, statePath); got != stateBefore {
		t.Fatalf("纯读改写了 .state.json:\nbefore=%s\nafter=%s", stateBefore, got)
	}
	if got := readFixtureFile(t, activePath); got != activeBefore {
		t.Fatalf("纯读改写了 active-profile: %q", got)
	}
}

// 服务启动路径仍按契约执行：pending 超时先回滚，再 MarkBootAttempt 新 active。
func TestBootStartupConfigStillRollsBackAndMarksAttempt(t *testing.T) {
	_, statePath, activePath := profileBootFixture(t, true)
	if _, _, err := loadStartupConfigWithProfile(""); err != nil {
		t.Fatalf("boot 读取应回滚到合法 profile a: %v", err)
	}
	if got := strings.TrimSpace(readFixtureFile(t, activePath)); got != "a" {
		t.Fatalf("active = %q, want a", got)
	}
	state := readFixtureState(t, statePath)
	if state.PendingProfile != "a" {
		t.Fatalf("pending = %q, want a", state.PendingProfile)
	}
	if state.LastError != "earlier failure" {
		t.Fatalf("last_error 被 boot 改写: %q", state.LastError)
	}
}

// app.Start 之前的失败（control_sync / relay / TLS / 路径 / PID 等）也必须
// MarkFailure → Rollback，并在错误里写明回滚目标。用 fake 注入，不起服务。
func TestPreStartFailureRollsBackBoot(t *testing.T) {
	root, statePath, activePath := profileBootFixture(t, false)
	// 把超时 pending 清掉，保证这里测的是 prepareServiceBoot 的回滚而不是 pending 兜底。
	if err := os.WriteFile(statePath, []byte(`{"last_good_profile":"a","pending_profile":"b"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, boot, err := loadStartupConfigWithProfile("")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}

	original := resolveServiceBootOptions
	t.Cleanup(func() { resolveServiceBootOptions = original })
	resolveServiceBootOptions = func(startupConfig, string, profile.Selection, string, string, bool) (serviceBootOptions, error) {
		return serviceBootOptions{}, errors.New("fake control_sync failure")
	}

	_, err = prepareServiceBoot(boot, cfg, "controller", "", "", false)
	if err == nil {
		t.Fatal("pre-start 失败应当返回错误")
	}
	if !strings.Contains(err.Error(), "fake control_sync failure") || !strings.Contains(err.Error(), `profile "a"`) {
		t.Fatalf("错误缺少原因或回滚目标: %v", err)
	}
	if !strings.Contains(err.Error(), "app.Start") {
		t.Fatalf("错误未标明 app.Start 之前的阶段: %v", err)
	}
	if got := strings.TrimSpace(readFixtureFile(t, activePath)); got != "a" {
		t.Fatalf("active = %q, want a", got)
	}
	state := readFixtureState(t, statePath)
	if state.PendingProfile != "" || !strings.Contains(state.LastError, "fake control_sync failure") {
		t.Fatalf("失败未记入状态: %+v", state)
	}
	if root == "" {
		t.Fatal("fixture root 为空")
	}
}

// 显式 -config 模式从不写状态指针，也不回滚。
func TestPreStartFailureWithExplicitConfigDoesNotRollback(t *testing.T) {
	_, statePath, activePath := profileBootFixture(t, false)
	explicit := filepath.Join(filepath.Dir(statePath), "b", "config.json")
	stateBefore := readFixtureFile(t, statePath)
	activeBefore := readFixtureFile(t, activePath)
	_, boot, err := loadStartupConfigWithProfile(explicit)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadStartupConfig(explicit)
	if err != nil {
		t.Fatal(err)
	}

	original := resolveServiceBootOptions
	t.Cleanup(func() { resolveServiceBootOptions = original })
	resolveServiceBootOptions = func(startupConfig, string, profile.Selection, string, string, bool) (serviceBootOptions, error) {
		return serviceBootOptions{}, errors.New("fake failure")
	}
	if _, err := prepareServiceBoot(boot, cfg, "controller", "", "", false); err == nil {
		t.Fatal("pre-start 失败应当返回错误")
	}
	if got := readFixtureFile(t, statePath); got != stateBefore {
		t.Fatalf("显式 -config 改写了 .state.json:\nbefore=%s\nafter=%s", stateBefore, got)
	}
	if got := readFixtureFile(t, activePath); got != activeBefore {
		t.Fatalf("显式 -config 改写了 active-profile: %q", got)
	}
}
