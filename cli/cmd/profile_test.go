package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/internal/profile"
)

func setupProfileXDG(t *testing.T) (*profile.Store, string) {
	t.Helper()
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	dir := filepath.Join(base, "mindfs")
	return profile.NewStore(dir), dir
}

func writeCLIProfile(t *testing.T, store *profile.Store, name, body string) {
	t.Helper()
	path := store.ConfigPath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// active-profile 指向哪份，启动就读哪份；显式 -config 永远压过指针。
func TestLoadStartupConfigUsesActiveProfile(t *testing.T) {
	store, dir := setupProfileXDG(t)
	writeCLIProfile(t, store, "worker-a", `{"role":"worker"}`)
	legacy := filepath.Join(dir, "config.json")
	if err := os.WriteFile(legacy, []byte(`{"role":"controller"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.ActivePath(), []byte("worker-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	role := ""
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if role != "worker" {
		t.Fatalf("role = %q, want worker from active profile", role)
	}

	cfg, err = loadStartupConfig(legacy)
	if err != nil {
		t.Fatal(err)
	}
	role = ""
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if role != "controller" {
		t.Fatalf("explicit -config role = %q, want controller", role)
	}
}

// A 正常 → 激活 B → B 变非法：启动必须回退到 A，并把指针改回 A。
func TestLoadStartupConfigRollsBackInvalidActiveProfile(t *testing.T) {
	store, _ := setupProfileXDG(t)
	writeCLIProfile(t, store, "a", `{"role":"worker"}`)
	writeCLIProfile(t, store, "b", `{"role":"worker"}`)
	if err := store.Activate("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkGood("a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Activate("b"); err != nil {
		t.Fatal(err)
	}
	// 激活后 B 被改坏（例如手工编辑或安装器写坏）。
	writeCLIProfile(t, store, "b", `{"role":"nonsense"}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	role := ""
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if role != "worker" {
		t.Fatalf("role = %q, want rollback profile a", role)
	}
	pointer, err := os.ReadFile(store.ActivePath())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(pointer)); got != "a" {
		t.Fatalf("active-profile after rollback = %q, want a", got)
	}
}

func TestProfileCommandListActivateValidate(t *testing.T) {
	store, _ := setupProfileXDG(t)
	writeCLIProfile(t, store, "worker-a", `{"role":"worker"}`)
	writeCLIProfile(t, store, "edge-a", `{"role":"edge","control_sync":{"enabled":true}}`)

	var buf bytes.Buffer
	handled, err := runProfileCommand([]string{"profile", "list"}, &buf)
	if !handled || err != nil {
		t.Fatalf("list handled=%t err=%v", handled, err)
	}
	out := buf.String()
	for _, want := range []string{"worker-a", "edge-a", "NAME"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list output missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	handled, err = runProfileCommand([]string{"profile", "activate", "worker-a"}, &buf)
	if !handled || err != nil {
		t.Fatalf("activate handled=%t err=%v", handled, err)
	}
	if !strings.Contains(buf.String(), "restart_required") {
		t.Fatalf("activate output missing restart_required:\n%s", buf.String())
	}
	if got := strings.TrimSpace(string(mustReadFile(t, store.ActivePath()))); got != "worker-a" {
		t.Fatalf("active-profile = %q", got)
	}

	buf.Reset()
	handled, err = runProfileCommand([]string{"profile", "validate"}, &buf)
	if !handled || err != nil {
		t.Fatalf("validate handled=%t err=%v", handled, err)
	}
	if !strings.Contains(buf.String(), "is valid") {
		t.Fatalf("validate output:\n%s", buf.String())
	}

	buf.Reset()
	handled, err = runProfileCommand([]string{"profile", "status"}, &buf)
	if !handled || err != nil {
		t.Fatalf("status handled=%t err=%v", handled, err)
	}
	if !strings.Contains(buf.String(), "name: worker-a") {
		t.Fatalf("status output:\n%s", buf.String())
	}
}

func TestProfileCommandRejectsPathTraversal(t *testing.T) {
	setupProfileXDG(t)
	var buf bytes.Buffer
	handled, err := runProfileCommand([]string{"profile", "activate", "../escape"}, &buf)
	if !handled || err == nil {
		t.Fatalf("path traversal must fail, handled=%t err=%v", handled, err)
	}
}

func TestProfileCommandIsNotHandledWithoutPrefix(t *testing.T) {
	var buf bytes.Buffer
	handled, err := runProfileCommand([]string{"--serve"}, &buf)
	if handled || err != nil {
		t.Fatalf("handled=%t err=%v, want not handled", handled, err)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

// 没有显式 -config 时，自启参数不能固化 profile 名或路径。
func TestAutoStartArgumentsOmitConfigWhenNotExplicit(t *testing.T) {
	got := strings.Join(autoStartArguments("127.0.0.1:9000", true, false, "", "", "", "", ""), " ")
	if strings.Contains(got, "--config") {
		t.Fatalf("autostart args must not pin a profile/config when -config is absent: %q", got)
	}
}

// 首次安装的 --init-config 应落到 profiles/default/config.json。
func TestInitConfigLandsInDefaultProfile(t *testing.T) {
	store, _ := setupProfileXDG(t)
	handled, err := runInitConfigCommand([]string{"--init-config"})
	if !handled || err != nil {
		t.Fatalf("init-config handled=%t err=%v", handled, err)
	}
	if _, err := os.Stat(store.ConfigPath(profile.DefaultName)); err != nil {
		t.Fatalf("init-config did not write profiles/default/config.json: %v", err)
	}
}

// --set-node-name 也必须写到同一个解析结果，而不是旧的 <config-dir>/config.json。
func TestSetNodeNameWritesResolvedProfileConfig(t *testing.T) {
	store, dir := setupProfileXDG(t)
	writeCLIProfile(t, store, "worker-a", `{"role":"worker"}`)
	if err := os.WriteFile(store.ActivePath(), []byte("worker-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if handled, err := runNodeNameCommand([]string{"--set-node-name", "node-x"}); !handled || err != nil {
		t.Fatalf("set-node-name handled=%t err=%v", handled, err)
	}
	if _, err := os.Stat(store.ConfigPath("worker-a")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("legacy config.json must not be created, stat err = %v", err)
	}
}
