package kanban

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

func TestProjectLegacyBinaryRelocation(t *testing.T) {
	ctx := t.Context()
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	legacyDB, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = legacyDB.Exec(legacyDrillTasksDDL); err != nil {
		t.Fatal(err)
	}
	if _, err = legacyDB.Exec(`INSERT INTO tasks (id, root_id, task_template_id, task_template_name, template_snapshot_json, created_at, updated_at) VALUES ('legacy-task','root-a','','','{}','2026-12-27','2026-12-27')`); err != nil {
		t.Fatal(err)
	}
	if err = legacyDB.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(TestDBTemplateEnv, legacyPath)
	t.Setenv(TestTaskDBDirEnv, filepath.Join(t.TempDir(), "databases"))
	parent := t.TempDir()
	old := fs.NewRootInfo("root-a", "root-a", filepath.Join(parent, "old"))
	moved := fs.NewRootInfo("root-a", "root-a", filepath.Join(parent, "moved"))
	store, err := NewTaskStore(old)
	if err != nil {
		t.Fatal(err)
	}
	if err = ensureProjectDialogSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	if err = MigrateProjectMessagingSchema(store.db); err != nil {
		t.Fatal(err)
	}
	ref := lcRef(old.ID, "legacy-binary", "instance")
	session := RouterSessionKeyForProjectContext(ref.ProjectID, ProjectMainContextKey)
	relative := ".mindfs/upload/2026-12-27/same.png"
	oldAbsolute := filepath.Join(old.SharedMetaDir(), "upload/2026-12-27/same.png")
	bodies := []string{"[file: " + relative + "]", "[file: " + oldAbsolute + "]"}
	for i, body := range bodies {
		id := []string{"relative", "absolute"}[i]
		_, err = store.db.ExecContext(ctx, `INSERT INTO project_dialog_messages (id,root_id,project_id,context_key,owner_id,seq,reply_id,body,origin,source,timeline,created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, id, old.ID, ref.ProjectID, ProjectMainContextKey, "", i+1, "reply-"+id, body, ProjectDialogOriginUser, "workspace", "project-main", "2026-12-27T00:00:00Z")
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.db.ExecContext(ctx, `INSERT INTO project_inbox_messages (request_id,root_id,project_id,session_key,payload_hash,body,binding_version,state,received_at) VALUES (?,?,?,?,?,?,?,'processed',?)`, "dialog:"+id, old.ID, ref.ProjectID, session, "hash", body, ref.Revision, "2026-12-27T00:00:00Z")
		if err != nil {
			t.Fatal(err)
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, 24, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 24; x++ {
			img.Set(x, y, color.RGBA{R: 220, G: 20, B: 30, A: 255})
		}
	}
	var original bytes.Buffer
	if err = png.Encode(&original, img); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(oldAbsolute), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(oldAbsolute, original.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	oldDB, err := taskDBPath(old)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	// Copy a closed database and upload into an independent root and reopen there.
	newDB, err := taskDBPath(moved)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(newDB), 0700); err != nil {
		t.Fatal(err)
	}
	legacySafetyTestCopyFile(t, oldDB, newDB)
	dest := filepath.Join(moved.SharedMetaDir(), "upload/2026-12-27/same.png")
	if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		t.Fatal(err)
	}
	legacySafetyTestCopyFile(t, oldAbsolute, dest)
	// Make the old root unavailable while leaving a different same-named file in the project tree.
	if err = os.Rename(old.RootPath, old.RootPath+"-unavailable"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(old.RootPath); !os.IsNotExist(err) {
		t.Fatalf("old root still available: %v", err)
	}
	if err = os.MkdirAll(filepath.Join(moved.RootPath, "other"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(moved.RootPath, "other/same.png"), []byte("wrong file"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewTaskStore(moved)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svc := NewService(testRoots{root: moved})
	svc.stores = map[string]*TaskStore{moved.ID: reopened}
	turn := &ProjectContextTurn{holder: &RouterService{service: svc, rootID: moved.ID}, RootID: moved.ID, ProjectID: ref.ProjectID, ContextKey: ProjectMainContextKey, Ref: ref}
	rows, err := projectAttachments(ctx, turn, 2, "relative", 0)
	if err != nil || len(rows) != 1 || len(rows[0].Items) != 1 || rows[0].Items[0].Path != relative || rows[0].Items[0].Kind != "image" {
		t.Fatalf("relative rows=%+v err=%v", rows, err)
	}
	raw, err := readProjectMedia(moved.SharedMetaDir(), strings.TrimPrefix(rows[0].Items[0].Path, ".mindfs/"))
	if err != nil || !bytes.Equal(raw, original.Bytes()) {
		t.Fatalf("original bytes differ: %v", err)
	}
	visual, err := projectImage(raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(visual, "data:image/jpeg;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := decoded.At(12, 12).RGBA()
	if r < 50000 || g > 12000 || b > 12000 {
		t.Fatalf("unexpected visual pixel %d %d %d", r, g, b)
	}
	rows, err = projectAttachments(ctx, turn, 2, "absolute", 0)
	if err != nil || len(rows) != 1 || len(rows[0].Items) != 0 {
		t.Fatalf("unattributed absolute path resolved: %+v %v", rows, err)
	}
}
