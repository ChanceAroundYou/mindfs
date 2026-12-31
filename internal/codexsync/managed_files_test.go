package codexsync

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func managedTestPaths(t *testing.T) Paths {
	t.Helper()
	root := t.TempDir()
	return Paths{AgentsRoot: filepath.Join(root, "managed"), StateDir: filepath.Join(root, "state")}
}

func TestManagedFilesCASBackupAndRetire(t *testing.T) {
	p := managedTestPaths(t)
	if files, err := ManagedFiles(p); err != nil || files == nil || len(files) != 0 {
		t.Fatalf("empty managed tree = %#v, %v", files, err)
	}
	if err := ManagedWrite(p, "skills/demo/SKILL.md", "", []byte("first\n")); err != nil {
		t.Fatal(err)
	}
	first := sha256.Sum256([]byte("first\n"))
	firstDigest := hex.EncodeToString(first[:])
	if err := ManagedWrite(p, "skills/demo/SKILL.md", "", []byte("overwrite\n")); err == nil {
		t.Fatal("create-only write overwrote an existing file")
	}
	if err := ManagedWrite(p, "skills/demo/SKILL.md", firstDigest, []byte("second\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := ManagedRead(p, "skills/demo/SKILL.md"); err != nil {
		t.Fatal(err)
	}
	if err := ManagedWrite(p, "skills/demo/SKILL.md", firstDigest, []byte("stale\n")); err == nil {
		t.Fatal("stale CAS write succeeded")
	}
	files, err := ManagedFiles(p)
	if err != nil || files["skills/demo/SKILL.md"] != digest([]byte("second\n")) {
		t.Fatalf("manifest = %#v, %v", files, err)
	}
	if err := ManagedSetMode(p, "skills/demo/SKILL.md", files["skills/demo/SKILL.md"], true); err != nil {
		t.Fatal(err)
	}
	executable, err := ManagedMode(p, "skills/demo/SKILL.md")
	if err != nil || !executable {
		t.Fatalf("owner executable = %v, %v", executable, err)
	}
	if err := ManagedRetire(p, "skills/demo/SKILL.md", files["skills/demo/SKILL.md"]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.AgentsRoot, "skills/demo/SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("retired file remains: %v", err)
	}
	backups, err := filepath.Glob(filepath.Join(p.StateDir, "managed-backups", "skills", "demo", "SKILL.md.*.bak"))
	if err != nil || len(backups) != 2 {
		t.Fatalf("expected two local backups, got %v (%v)", backups, err)
	}
}

func TestImportManagedFilesFiltersAndPreservesSource(t *testing.T) {
	p := managedTestPaths(t)
	source := filepath.Join(t.TempDir(), "legacy")
	writeManagedTestFile(t, source, "skills/one/SKILL.md", "name: one\n")
	writeManagedTestFile(t, source, "claude/settings.shared.json", `{"model":"${MODEL}"}`)
	writeManagedTestFile(t, source, "codex/scripts/sync-codex.sh", "should not import\n")
	writeManagedTestFile(t, source, "claude/settings.local.json", "local only\n")
	writeManagedTestFile(t, source, "mcp/local-rag/.env", "excluded\n")
	if err := ImportManagedFiles(p, source); err != nil {
		t.Fatal(err)
	}
	if ManagedReady(p) {
		t.Fatal("legacy import must not set replica readiness marker")
	}
	files, err := ManagedFiles(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"skills/one/SKILL.md", "claude/settings.shared.json"} {
		if _, ok := files[name]; !ok {
			t.Errorf("expected %q in manifest", name)
		}
	}
	for _, name := range []string{"codex/scripts/sync-codex.sh", "claude/settings.local.json", "mcp/local-rag/.env"} {
		if _, ok := files[name]; ok {
			t.Errorf("unexpected excluded path %q in manifest", name)
		}
	}
	if _, err := os.Stat(filepath.Join(source, "skills/one/SKILL.md")); err != nil {
		t.Fatalf("source was changed: %v", err)
	}
	if err := ImportManagedFiles(p, source); err != nil {
		t.Fatalf("idempotent second import: %v", err)
	}
}

func TestImportManagedFilesConflictsSensitiveAndEmpty(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source")
	p := managedTestPaths(t)
	writeManagedTestFile(t, source, "skills/a/SKILL.md", "source\n")
	if err := os.MkdirAll(filepath.Join(p.AgentsRoot, "skills/a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.AgentsRoot, "skills/a/SKILL.md"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ImportManagedFiles(p, source); err == nil || ManagedReady(p) {
		t.Fatal("conflicting import succeeded or marked ready")
	}
	if got, _ := os.ReadFile(filepath.Join(p.AgentsRoot, "skills/a/SKILL.md")); string(got) != "local\n" {
		t.Fatal("conflict overwrote local file")
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ImportManagedFiles(managedTestPaths(t), empty); err == nil {
		t.Fatal("empty source was marked imported")
	}
	sensitive := managedTestPaths(t)
	secretSource := filepath.Join(t.TempDir(), "secret-source")
	writeManagedTestFile(t, secretSource, "skills/a/SKILL.md", "api_key=sk-12345678901234567890abcdef\n")
	if err := ImportManagedFiles(sensitive, secretSource); err == nil || ManagedReady(sensitive) {
		t.Fatal("credential-like import succeeded or marked ready")
	}
}

func TestManagedPathsRejectTraversalAndSymlinks(t *testing.T) {
	p := managedTestPaths(t)
	if err := ManagedWrite(p, "skills/../codex/config.toml", "", []byte("model = \"x\"\n")); err == nil {
		t.Fatal("noncanonical path accepted")
	}
	if err := os.MkdirAll(p.AgentsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("safe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(p.AgentsRoot, "skills")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := ManagedRead(p, "skills/demo/SKILL.md"); err == nil {
		t.Fatal("symlink parent was followed")
	}
}

func TestManagedReadyMarkerAndValidatedConfig(t *testing.T) {
	p := managedTestPaths(t)
	if ManagedReady(p) {
		t.Fatal("fresh tree is ready")
	}
	if err := MarkManagedReady(p); err != nil || !ManagedReady(p) {
		t.Fatalf("mark ready: %v", err)
	}
	if err := ManagedWrite(p, "codex/config.toml", "", []byte("api_key = \"literal-secret-value\"\n")); err == nil {
		t.Fatal("invalid config was accepted")
	}
	if err := ManagedWrite(p, "codex/config.toml", "", []byte("model = \"gpt\"\n")); err != nil {
		t.Fatal(err)
	}
	if err := ManagedWrite(p, "skills/demo/SKILL.md", "", []byte(strings.Repeat("x", 5))); err != nil {
		t.Fatal(err)
	}
}

func writeManagedTestFile(t *testing.T, root, name, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
