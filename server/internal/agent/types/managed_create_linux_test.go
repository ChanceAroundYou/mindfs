//go:build linux

package types

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedCreateNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "report.md")
	data := "mine"
	_, err := CreateManagedTextFile(t.Context(), dir, "report.md", &data, func() error { return nil }, func(publish func() error) error {
		if err := os.WriteFile(name, []byte("other writer"), 0600); err != nil {
			t.Fatal(err)
		}
		return publish()
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("concurrent creation %v", err)
	}
	got, err := os.ReadFile(name)
	entries, listErr := os.ReadDir(dir)
	if err != nil || string(got) != "other writer" || listErr != nil || len(entries) != 1 {
		t.Fatalf("unexpected data or leftover file: %q %v %v %v", got, err, entries, listErr)
	}
}
