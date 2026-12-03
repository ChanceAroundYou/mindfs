package update

import (
	"path/filepath"
	"testing"
)

func TestSafeArchiveTargetRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	cases := []string{"../escape", "/tmp/escape", ".."}
	for _, name := range cases {
		if _, err := safeArchiveTarget(root, name); err == nil {
			t.Fatalf("safeArchiveTarget(%q) error = nil, want error", name)
		}
	}
	if target, err := safeArchiveTarget(root, "mindfs_v1.2.3/mindfs"); err != nil {
		t.Fatalf("safeArchiveTarget(valid) error = %v", err)
	} else if !stringsHasPrefix(target, root) {
		t.Fatalf("target %q does not stay under %q", target, root)
	}
}

func TestExtractTarGzRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "bad.tar.gz")
	if err := writeTarGz(archivePath, "../escape", "bad"); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGz(archivePath, filepath.Join(dir, "out")); err == nil {
		t.Fatal("extractTarGz() error = nil, want traversal error")
	}
}

func TestExtractZipRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "bad.zip")
	if err := writeZip(archivePath, "../escape", "bad"); err != nil {
		t.Fatal(err)
	}
	if err := extractZip(archivePath, filepath.Join(dir, "out")); err == nil {
		t.Fatal("extractZip() error = nil, want traversal error")
	}
}
