package mindfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWriterGateConcurrentOverlappingWriters(t *testing.T) {
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(parent, alias); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][2]string{{parent, parent}, {parent, alias}, {parent, child}, {child, parent}} {
		t.Run(filepath.Base(paths[0])+"-"+filepath.Base(paths[1]), func(t *testing.T) {
			gate := NewWriterGate()
			start := make(chan struct{})
			entered := make(chan struct{}, 2)
			unblock := make(chan struct{})
			var active, maximum atomic.Int32
			var wg sync.WaitGroup
			for _, path := range paths {
				wg.Add(1)
				go func(path string) {
					defer wg.Done()
					<-start
					release, err := gate.AcquireWorkspace(context.Background(), path, "")
					if err != nil {
						t.Error(err)
						return
					}
					n := active.Add(1)
					if n > 1 {
						maximum.Store(n)
					}
					entered <- struct{}{}
					<-unblock
					active.Add(-1)
					release()
				}(path)
			}
			close(start)
			<-entered
			select {
			case <-entered:
				t.Error("overlapping writers entered together")
			case <-time.After(50 * time.Millisecond):
			}
			unblock <- struct{}{}
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("waiting writer did not enter after release")
			}
			unblock <- struct{}{}
			wg.Wait()
			if maximum.Load() > 1 {
				t.Fatal("overlapping writers ran concurrently")
			}
		})
	}
}

func TestWriterGateRealNestedGitWorktree(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", root)
	git("-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "initial")
	nested := filepath.Join(root, "linked")
	git("-C", root, "worktree", "add", "-b", "linked", nested)
	gate := NewWriterGate()
	release, err := gate.AcquireWorkspace(context.Background(), root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	other, err := gate.AcquireWorkspace(ctx, nested, "")
	if err != nil {
		t.Fatalf("independent linked worktree blocked: %v", err)
	}
	other()
	if !projectWorkspaceSeparateCheckouts(t.Context(), root, nested) {
		t.Fatal("linked worktree boundary not recognized")
	}
	fake := filepath.Join(root, "fake")
	if err := os.Mkdir(fake, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, ".git"), []byte("not a worktree"), 0600); err != nil {
		t.Fatal(err)
	}
	if projectWorkspaceSeparateCheckouts(t.Context(), root, fake) {
		t.Fatal("invalid marker treated as checkout boundary")
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if r, err := gate.AcquireWorkspace(ctx2, fake, ""); err != context.DeadlineExceeded {
		if r != nil {
			r()
		}
		t.Fatalf("invalid marker bypassed lock: %v", err)
	}
}

func TestWriterGateSharedAndDescendantIntent(t *testing.T) {
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	for _, p := range []string{first, second} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	gate := NewWriterGate()
	shared, err := gate.AcquireWorkspaceShared(context.Background(), root, "main")
	if err != nil {
		t.Fatal(err)
	}
	shared2, err := gate.AcquireWorkspaceShared(context.Background(), root, "other")
	if err != nil {
		t.Fatal(err)
	}
	shared2()
	if !gate.IsWorkspaceHeld(first, "") {
		t.Fatal("ancestor writer not visible")
	}
	if ok, release := gate.TryAcquireWorkspace(first, ""); ok {
		release()
		t.Fatal("child bypassed shared parent")
	}
	shared()
	child, err := gate.AcquireWorkspace(context.Background(), first, "")
	if err != nil {
		t.Fatal(err)
	}
	if !gate.IsWorkspaceHeld(root, "") {
		t.Fatal("descendant intent not visible")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if r, err := gate.AcquireWorkspaceShared(ctx, root, ""); err != context.DeadlineExceeded {
		if r != nil {
			r()
		}
		t.Fatalf("shared parent bypassed child: %v", err)
	}
	sibling, err := gate.AcquireWorkspace(context.Background(), second, "")
	if err != nil {
		t.Fatal(err)
	}
	sibling()
	child()
	if ok, release := gate.TryAcquireWorkspace(root, ""); !ok {
		t.Fatal("ancestor remained held")
	} else {
		release()
	}
}

func TestWriterGateMissingChildSymlinkIdentity(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	a := normalizeWorkspaceKey(filepath.Join(root, "missing", "child"), "main")
	b := normalizeWorkspaceKey(filepath.Join(alias, "missing", "child"), "other")
	if a != b {
		t.Fatalf("missing child identities differ: %v %v", a, b)
	}
}

func TestWriterGateCancelledBeforeAcquiringFreeWorkspace(t *testing.T) {
	gate := NewWriterGate()
	root := t.TempDir()
	child := filepath.Join(root, "child")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, acquire := range []func(context.Context, string, string) (func(), error){gate.AcquireWorkspace, gate.AcquireWorkspaceShared} {
		release, err := acquire(ctx, child, "")
		if release != nil {
			release()
		}
		if err != context.Canceled || release != nil {
			t.Fatalf("cancelled writer acquired a free workspace: %v", err)
		}
		if gate.IsWorkspaceHeld(root, "") {
			t.Fatal("cancelled writer leaked a parent intent")
		}
	}
}
