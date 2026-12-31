package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func requireSnapshotHost(t *testing.T) {
	t.Helper()
	if os.Getenv("MINDFS_TEST_ISOLATED_CHECKS") != "1" {
		t.Skip("set MINDFS_TEST_ISOLATED_CHECKS=1 for Linux bubblewrap integration")
	}
}

func TestSnapshotCheckRejectsScript(t *testing.T) {
	for _, cmd := range []string{"wc -w; id", "git push", "wc -w /etc/passwd", "git diff --check x", "sh -c", "wc -l"} {
		if got, err := checkTextSnapshot(t.Context(), cmd, "text", func() error { return nil }); err == nil || got != "" {
			t.Errorf("accepted %s", cmd)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := checkTextSnapshot(ctx, "wc -w", "text", func() error { return ctx.Err() }); err == nil || got != "" {
		t.Fatal("accepted cancelled check")
	}
}

func TestSnapshotCheckShell(t *testing.T) {
	requireSnapshotHost(t)
	f := newLCReadFixture(t)
	run := f.env.projectReadOnlyShell().Handler
	for _, tc := range []struct{ cmd, result string }{
		{`["wc","-w","docs/guide.md"]`, "5"},
		{`["git","diff","--check","docs/guide.md"]`, "clean"},
	} {
		got, err := run(t.Context(), json.RawMessage(`{"argv":`+tc.cmd+`}`))
		var out map[string]string
		if err != nil || json.Unmarshal([]byte(got), &out) != nil || out["result"] != tc.result || out["version"] == "" || out["scope"] != "file_snapshot" {
			t.Fatalf("%s: %q %v", tc.cmd, got, err)
		}
	}
	for _, cmd := range []string{`["wc","-w","../outside"]`, `["git","hash-object",".env"]`, `["wc","-w","/etc/passwd"]`, `["git","hash-object","--stdin"]`} {
		if out, err := run(t.Context(), json.RawMessage(`{"argv":`+cmd+`}`)); err == nil || out != "" {
			t.Errorf("allowed %s", cmd)
		}
	}
	for _, tc := range []struct{ cmd, text, want string }{
		{"git diff --check", "bad  \n", "whitespace_errors"},
		{"git hash-object", "hello\n", "ce013625030ba8dba906f756967f9e9ca394464a"},
		{"wc -c", "$(echo do-not-execute)", "22"},
	} {
		got, err := checkTextSnapshot(t.Context(), tc.cmd, tc.text, func() error { return nil })
		if err != nil || !strings.Contains(got, `"result":"`+tc.want+`"`) {
			t.Errorf("%s: %q %v", tc.cmd, got, err)
		}
	}
	calls := 0
	got, err := checkTextSnapshot(t.Context(), "wc -w", "sample", func() error {
		calls++
		if calls > 1 {
			return ErrRouterReadUnauthorized
		}
		return nil
	})
	if !errors.Is(err, ErrRouterReadUnauthorized) || got != "" {
		t.Fatal("returned revoked output")
	}
}
