package profile

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// 记录里的 last_good / previous_good 都损坏时，要扫 profiles/*/config.json，
// 找到更早但合法的 a；全坏时明确返回空目标。
func TestRollbackTargetValidatesRecordedAndScansFallback(t *testing.T) {
	store := newTestStore(t)
	writeProfile(t, store, "a", `{"role":"controller"}`)
	writeFileAt(t, store.ConfigPath("b"), `{broken`, 0o600)
	writeFileAt(t, store.ConfigPath("c"), `{"role":"nonsense"}`, 0o600)
	writeFileAt(t, filepath.Join(store.ProfileDir("a"), StateFileName),
		`{"last_known_good":true,"applied_at":"2026-01-01T00:00:00Z"}`, 0o600)
	if err := store.saveState(State{LastGoodProfile: "b", PreviousGoodProfile: "c"}); err != nil {
		t.Fatal(err)
	}
	if got := store.RollbackTarget("b"); got != "a" {
		t.Fatalf("RollbackTarget = %q, want a", got)
	}

	// 全坏：没有合法兜底，必须明确无目标（而不是静默把坏配置写成回滚目标）。
	broken := newTestStore(t)
	writeFileAt(t, broken.ConfigPath("bad"), `{broken`, 0o600)
	if err := broken.saveState(State{LastGoodProfile: "bad"}); err != nil {
		t.Fatal(err)
	}
	if got := broken.RollbackTarget("other"); got != "" {
		t.Fatalf("RollbackTarget with no valid candidate = %q, want empty", got)
	}
	if _, err := broken.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, active, err := broken.activeName(); err != nil || active {
		t.Fatalf("no-target rollback must not write active: active=%t err=%v", active, err)
	}
}

// 两个 Store 实例交替写状态；放大读-改-写窗口后，两次不同字段的更新都必须保留。
func TestConcurrentStateMutationsKeepBothFields(t *testing.T) {
	root := t.TempDir()
	storeA, storeB := NewStore(root), NewStore(root)
	writeProfile(t, storeA, "a", `{"role":"controller"}`)
	if err := storeA.saveState(State{LastGoodProfile: "a"}); err != nil {
		t.Fatal(err)
	}

	previous := loadStateAfterHook
	t.Cleanup(func() { loadStateAfterHook = previous })
	loadStateAfterHook = func() { time.Sleep(2 * time.Millisecond) }

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = storeA.MarkGood("a") }()
	go func() { defer wg.Done(); _ = storeB.MarkFailure("a", errors.New("boom")) }()
	wg.Wait()

	state, err := storeB.LoadState()
	if err != nil {
		t.Fatalf("并发写入后状态损坏: %v", err)
	}
	if state.LastGoodProfile != "a" || state.LastError != "boom" || state.PendingProfile != "" {
		t.Fatalf("并发写入丢失更新: %+v", state)
	}
}

// Activate 与 Rollback 交错：active 指针和 state 都必须自洽，不能出现半写。
func TestConcurrentActivateAndRollbackStayConsistent(t *testing.T) {
	root := t.TempDir()
	storeA, storeB := NewStore(root), NewStore(root)
	for _, name := range []string{"a", "b"} {
		writeProfile(t, storeA, name, `{"role":"worker"}`)
	}
	if err := storeA.saveState(State{LastGoodProfile: "a", PreviousGoodProfile: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := storeA.writeActive("b"); err != nil {
		t.Fatal(err)
	}
	previous := loadStateAfterHook
	t.Cleanup(func() { loadStateAfterHook = previous })
	loadStateAfterHook = func() { time.Sleep(time.Millisecond) }

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _ = storeA.Activate("b") }()
		go func() { defer wg.Done(); _, _ = storeB.Rollback() }()
		wg.Wait()
	}
	name, active, err := storeA.activeName()
	if err != nil || !active || (name != "a" && name != "b") {
		t.Fatalf("并发后 active = %q (has=%t, err=%v)", name, active, err)
	}
	state, err := storeB.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if state.PendingProfile != "" || (state.LastGoodProfile != "a" && state.LastGoodProfile != "b") {
		t.Fatalf("并发后状态不自洽: %+v", state)
	}
}

// 迁移时在 state 里留下 legacy_default 标记；旧 config.json 后来被删掉，
// 运行时目录仍指向 Root，不悄悄切到 profiles/default。
func TestLegacyDefaultMarkerKeepsRuntimeDirsAfterLegacyFileRemoved(t *testing.T) {
	store := newTestStore(t)
	legacy := filepath.Join(store.Root, ConfigFileName)
	writeFileAt(t, legacy, `{"role":"controller"}`, 0o600)
	if err := store.EnsureMigrated(); err != nil {
		t.Fatal(err)
	}
	state, err := store.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if !state.LegacyDefault {
		t.Fatalf("迁移未写入 legacy_default: %+v", state)
	}
	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.StateDir != store.Root || sel.TokenDir != store.Root {
		t.Fatalf("迁移后运行时目录 = %q/%q, want %q", sel.StateDir, sel.TokenDir, store.Root)
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	sel, err = store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if sel.StateDir != store.Root || sel.TokenDir != store.Root {
		t.Fatalf("删除旧 config 后运行时目录 = %q/%q, want %q", sel.StateDir, sel.TokenDir, store.Root)
	}

	// 没有标记、旧文件也不存在的实例保持原有行为：指向 profiles/default。
	fresh := newTestStore(t)
	writeProfile(t, fresh, DefaultName, `{"role":"controller"}`)
	if err := fresh.saveState(State{LastGoodProfile: DefaultName}); err != nil {
		t.Fatal(err)
	}
	if err := fresh.writeActive(DefaultName); err != nil {
		t.Fatal(err)
	}
	sel, err = fresh.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if want := fresh.ProfileDir(DefaultName); sel.StateDir != want || sel.TokenDir != want {
		t.Fatalf("无标记实例的运行时目录 = %q/%q, want %q", sel.StateDir, sel.TokenDir, want)
	}
}
