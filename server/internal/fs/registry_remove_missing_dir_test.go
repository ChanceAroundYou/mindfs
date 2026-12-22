package fs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryRemoveDoesNotRecreateDeletedConfigDir(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	rootDir := filepath.Join(base, "project")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(filepath.Join(configDir, "registry.json"))
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upsert(rootDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(configDir); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Remove(rootDir); err != nil {
		t.Fatalf("remove after config dir deleted: %v", err)
	}
	if _, err := os.Stat(configDir); !os.IsNotExist(err) {
		t.Fatalf("config dir was resurrected, stat err=%v", err)
	}
}
