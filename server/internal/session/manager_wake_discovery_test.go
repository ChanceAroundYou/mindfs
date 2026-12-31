package session

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"
)

func TestDiscoverSessionWakesReadOnly(t *testing.T) {
	root := fs.RootInfo{ID: "project", MetaRoot: t.TempDir()}
	ctx := context.Background()
	found, err := HasActiveSessionWakeOnDisk(ctx, root, "u_test")
	if err != nil || found {
		t.Fatalf("empty: %v %v", found, err)
	}
	if _, err := os.Stat(root.MetaDir()); !os.IsNotExist(err) {
		t.Fatalf("created metadata: %v", err)
	}
	path := filepath.Join(root.MetaDir(), filepath.FromSlash(sessionDBPath))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE unrelated (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	found, err = HasActiveSessionWakeOnDisk(ctx, root, "u_test")
	if err != nil || found {
		t.Fatalf("old schema: %v %v", found, err)
	}
	if _, err = db.Exec(sessionWakeSchema); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO session_wakes VALUES ('s','id','2026-01-01T00:00:00Z','p','waiting','','other','b')`); err != nil {
		t.Fatal(err)
	}
	found, err = HasActiveSessionWakeOnDisk(ctx, root, "u_test")
	if err != nil || found {
		t.Fatalf("other owner: %v %v", found, err)
	}
	if _, err = db.Exec(`UPDATE session_wakes SET user_id='u_test', status='cancelled'`); err != nil {
		t.Fatal(err)
	}
	found, err = HasActiveSessionWakeOnDisk(ctx, root, "u_test")
	if err != nil || found {
		t.Fatalf("cancelled: %v %v", found, err)
	}
	if _, err = db.Exec(`UPDATE session_wakes SET status='submitted'`); err != nil {
		t.Fatal(err)
	}
	found, err = HasActiveSessionWakeOnDisk(ctx, root, "u_test")
	if err != nil || !found {
		t.Fatalf("submitted: %v %v", found, err)
	}
	db.Close()
	linked := path + ".other"
	if err := os.Rename(path, linked); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+sessionDBLinkExt, []byte(linked), 0600); err != nil {
		t.Fatal(err)
	}
	found, err = HasActiveSessionWakeOnDisk(ctx, root, "u_test")
	if err != nil || !found {
		t.Fatalf("linked: %v %v", found, err)
	}
}

func TestSessionWakeReadOnlySQLiteURI(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{`C:\Users\A B\sessions.db`, "file:///C:/Users/A%20B/sessions.db?mode=ro&_pragma=busy_timeout%285000%29"},
		{`\\server\share\sessions.db`, "file:////server/share/sessions.db?mode=ro&_pragma=busy_timeout%285000%29"},
		{`/var/a #1.db`, "file:///var/a%20%231.db?mode=ro&_pragma=busy_timeout%285000%29"},
	} {
		if got := sessionWakeReadOnlyURI(tc.path); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.path, got, tc.want)
		}
	}
}
