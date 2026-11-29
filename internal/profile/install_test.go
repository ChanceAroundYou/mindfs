package profile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const installTestConfig = `{"role":"controller","node":{"id":"new-control"},"control_sync":{"role":"primary","instance_id":"new-control","token_file":"/tmp/never-read"}}`

func TestInstallCreatesPrivateProfile(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	token := []byte("shared-token\n")
	if err := store.Install("successor", []byte(installTestConfig), token); err != nil {
		t.Fatalf("Install: %v", err)
	}
	dir := store.ProfileDir("successor")
	for _, name := range []string{"config.json", "control_sync.token"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("%s mode = %o, want 600", name, got)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "control_sync.token")); err != nil || string(got) != string(token) {
		t.Fatalf("token = %q, err = %v", got, err)
	}
	if err := store.Install("successor", []byte(installTestConfig), token); !errors.Is(err, ErrProfileExists) {
		t.Fatalf("second Install error = %v, want ErrProfileExists", err)
	}
}

func TestInstallRejectsInvalidConfigAndLeavesNoToken(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	err := store.Install("broken", []byte(`{"role":"worker","control_sync":{"role":"primary"}}`), []byte("token"))
	if err == nil {
		t.Fatal("Install accepted worker+control_sync")
	}
	dir := store.ProfileDir("broken")
	if _, err := os.Stat(filepath.Join(dir, "control_sync.token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token left behind after invalid config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config left behind after invalid config: %v", err)
	}
}

func TestInstallAllowsStagingDirectoryOnly(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	dir := store.ProfileDir("staged")
	if err := os.MkdirAll(filepath.Join(dir, ".transfer"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.Install("staged", []byte(installTestConfig), []byte("token")); err != nil {
		t.Fatalf("Install with staging dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".transfer")); err != nil {
		t.Fatalf("staging dir was removed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Install("staged", []byte(installTestConfig), []byte("token")); !errors.Is(err, ErrProfileExists) {
		t.Fatalf("Install with foreign file error = %v, want ErrProfileExists", err)
	}
}
