package kanban

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProjectDeliveryBaseline(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	plain, err := CaptureProjectDeliveryBaseline(ctx, dir)
	if err != nil || plain.Git {
		t.Fatalf("non-git: %+v %v", plain, err)
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, e := c.CombinedOutput(); e != nil {
			t.Fatalf("git %v: %v %s", args, e, out)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "file")
	git("commit", "-m", "one")
	first, err := CaptureProjectDeliveryBaseline(ctx, dir)
	if err != nil || !first.Git || first.Dirty || first.Commit == "" {
		t.Fatalf("first: %+v %v", first, err)
	}
	if err = VerifyProjectDeliveryBaseline(ctx, dir, first); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = VerifyProjectDeliveryBaseline(ctx, dir, first); err == nil {
		t.Fatal("dirty workspace accepted")
	}
	git("add", "file")
	git("commit", "-m", "two")
	if err = VerifyProjectDeliveryBaseline(ctx, dir, first); err == nil {
		t.Fatal("changed commit accepted")
	}
	if err = VerifyProjectDeliveryBaseline(ctx, dir, plain); err == nil {
		t.Fatal("git identity change accepted")
	}
}
