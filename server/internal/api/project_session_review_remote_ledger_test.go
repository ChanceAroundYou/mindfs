package api

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

// Only a task mapping exists at B. EnsureProjectContext would also install
// a project owner, which would mask a dependency on a second controller.
func seedMappedWorkerTask(t *testing.T, svc *mindfs.Service, ref controlsync.ProjectRef) string {
	t.Helper()
	if _, found, err := svc.ProjectContextForTask(t.Context(), ref.RootID, "worker-task"); err != nil || found {
		t.Fatalf("unexpected binding %v %v", found, err)
	}
	db := isolatedTaskDB(t)
	key := mindfs.ProjectTaskContextKey("worker-task")
	if _, err := db.Exec(`INSERT INTO project_contexts(project_id,context_key,owner_id,node_id,root_id,root_instance,revision,task_id,session_key,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'worker-task',?,'now','now')`, ref.ProjectID, key, mindfs.ProjectMainContextKey, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, mindfs.RouterSessionKeyForProjectContext(ref.ProjectID, key)); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(os.Getenv(mindfs.TestTaskDBDirEnv), "mindfs-tasks-*", "mindfs-tasks.db"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected one worker DB: %v %v", paths, err)
	}
	return paths[0]
}

func verifyReviewLedgers(t *testing.T, peerPath, requestID, wakeID string) {
	t.Helper()
	origin := isolatedTaskDB(t)
	peer, err := sql.Open("sqlite", "file:"+peerPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	check := func(db *sql.DB, want int, q string, args ...any) {
		t.Helper()
		var count int
		if err := db.QueryRow(q, args...).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: got %d want %d err=%v", q, count, want, err)
		}
	}
	for _, db := range []*sql.DB{origin, peer} {
		check(db, 1, `SELECT count(*) FROM project_session_reviews`)
		check(db, 1, `SELECT count(*) FROM project_session_reviews WHERE request_id=? AND attempts=1 AND delivery_state='submitted'`, requestID)
	}
	check(peer, 0, `SELECT count(*) FROM project_owners`)
	check(peer, 0, `SELECT count(*) FROM project_contexts WHERE context_key=?`, mindfs.ProjectMainContextKey)
	check(origin, 1, `SELECT count(*) FROM project_dialog_messages WHERE origin=?`, mindfs.ProjectDialogOriginEvent)
	check(origin, 1, `SELECT count(*) FROM project_dialog_messages WHERE id=? AND client_message_id=?`, wakeID, "psr-event:"+requestID)
	check(origin, 1, `SELECT count(*) FROM project_inbox_messages WHERE request_id=?`, requestID)
}

// Model the interval after claim but before the Worker gets a submission receipt.
func simulatePendingReviewDelivery(t *testing.T, path, id string, probe func()) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	set := func(state string) {
		t.Helper()
		res, err := db.Exec(`UPDATE project_session_reviews SET delivery_state=? WHERE request_id=?`, state, id)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); n != 1 || err != nil {
			t.Fatalf("could not set peer state %v %v", n, err)
		}
	}
	set("dispatching")
	probe()
	set("submitted")
}
