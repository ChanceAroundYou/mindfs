package mindfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestScopedDeliveryBaseline(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if b, e := c.CombinedOutput(); e != nil {
			t.Fatalf("git %v: %v %s", args, e, b)
		}
	}
	write := func(name, value string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); e != nil {
			t.Fatal(e)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	write("delivery", "one")
	write("other", "one")
	git("add", ".")
	git("commit", "-m", "initial")
	base, err := CaptureScopedProjectDeliveryBaseline(ctx, dir, []string{"delivery"})
	if err != nil {
		t.Fatal(err)
	}
	write("other", "two")
	write("untracked", "x")
	if err = VerifyProjectDeliveryBaseline(ctx, dir, base); err != nil {
		t.Fatalf("unrelated dirty: %v", err)
	}
	git("add", "other")
	git("commit", "-m", "unrelated")
	if err = VerifyProjectDeliveryBaseline(ctx, dir, base); err != nil {
		t.Fatalf("unrelated commit: %v", err)
	}
	git("checkout", "-b", "other-branch")
	if err = VerifyProjectDeliveryBaseline(ctx, dir, base); err == nil {
		t.Fatal("different branch accepted")
	}
	git("checkout", "-")
	write("delivery", "two")
	if err = VerifyProjectDeliveryBaseline(ctx, dir, base); err == nil {
		t.Fatal("scope dirty accepted")
	}
	git("add", "delivery")
	git("commit", "-m", "delivery")
	if err = VerifyProjectDeliveryBaseline(ctx, dir, base); err == nil {
		t.Fatal("scope commit accepted")
	}
}
