package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

func TestProjectUploadProvenance(t *testing.T) {
	ctx := t.Context()
	t.Setenv(TestTaskDBDirEnv, t.TempDir())
	f := newLCDialogActionFixture(t, "move-evidence", nil)
	src := f.store.root
	rel := "upload/2026-12-27/proof.txt"
	first := filepath.Join(src.SharedMetaDir(), rel)
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(first, "original")
	input := ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Timeline: "project-main", ClientMessageID: "move-1",
		Body: "[file: " + first + "]\n[file: .mindfs/upload/2026-12-27/next.txt]"}
	msg, created, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil || !created || len(msg.Attachments) != 2 {
		t.Fatalf("source: %+v %v", msg, err)
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, msg, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	// Simulate a historical receipted message without any caller-provided attachment metadata.
	input.ClientMessageID = "move-2"
	legacy, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, legacy, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.db.ExecContext(ctx, "UPDATE project_dialog_messages SET attachments_json='[]' WHERE id=?", legacy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.db.ExecContext(ctx, "DELETE FROM project_upload_proofs WHERE message_id=?", legacy.ID); err != nil {
		t.Fatal(err)
	}
	binding := f.mainBinding(t)
	expected := map[int]string{1: uploadDigest([]byte("original"))}
	write(first, "replacement")
	if err = f.store.BindLegacyUploadSnapshot(ctx, binding, legacy.ID, expected); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("accepted replaced file: %v", err)
	}
	write(first, "original")
	for range 2 {
		if err = f.store.BindLegacyUploadSnapshot(ctx, binding, legacy.ID, expected); err != nil {
			t.Fatal(err)
		}
	}
	f.rs.Close()
	if err = f.store.Close(); err != nil {
		t.Fatal(err)
	}
	dst := fs.NewRootInfo(src.ID, src.ID, t.TempDir())
	sourceDB, err := taskDBPath(src)
	if err != nil {
		t.Fatal(err)
	}
	destDB, err := taskDBPath(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(destDB), 0700); err != nil {
		t.Fatal(err)
	}
	legacySafetyTestCopyFile(t, sourceDB, destDB)
	dest := filepath.Join(dst.SharedMetaDir(), rel)
	write(dest, "original")
	write(filepath.Join(dst.SharedMetaDir(), "upload/2026-12-27/next.txt"), "relative")
	if err = os.Rename(first, first+".offline"); err != nil {
		t.Fatal(err)
	}
	svc := NewService(testRoots{root: dst})
	svc.SetRouterConfig(f.svc.RouterConfig())
	svc.SetRouterAgent(f.agent)
	svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	rs := svc.RouterServiceForRoot(dst.ID)
	store := rs.taskStore()
	defer store.Close()
	defer rs.Close()
	cap := lcVerifiedReadCap()
	cap.Adapter = "codex"
	svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: dst.RootPath, Capability: cap})
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		var read RouterToolSpec
		for _, tool := range req.Tools {
			if tool.Name == "router_read_attachment" {
				read = tool
			}
		}
		if read.Handler == nil {
			t.Fatal("attachment tool missing")
		}
		for _, id := range []string{msg.ID, legacy.ID} {
			args := []byte(`{"message_id":"` + id + `","order":1}`)
			got, e := read.Handler(ctx, args)
			if e != nil || !strings.Contains(got, "original") {
				t.Fatalf("lost absolute attachment %s: %q %v", id, got, e)
			}
			write(dest, "unrelated")
			if got, e = read.Handler(ctx, args); e == nil || got != "" {
				t.Fatalf("different content accepted %q %v", got, e)
			}
			write(dest, "original")
			got, e = read.Handler(ctx, []byte(`{"message_id":"`+id+`","order":2}`))
			if e != nil || !strings.Contains(got, "relative") {
				t.Fatalf("renumbered relative attachment %q %v", got, e)
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	follow := input
	follow.ClientMessageID = "move-3"
	follow.Body = "check earlier files"
	current, _, err := svc.PostProjectDialogMessage(ctx, follow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.RunProjectDialogTurn(ctx, current, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	input.ClientMessageID = "move-1"
	got, created, err := svc.PostProjectDialogMessage(ctx, input)
	if err != nil || created || got.ID != msg.ID || got.Body != input.Body {
		t.Fatalf("replay changed: %+v %v", got, err)
	}
	input.Body += " changed"
	if _, _, err = svc.PostProjectDialogMessage(ctx, input); !errors.Is(err, ErrQueuedMessageConflict) {
		t.Fatalf("changed replay: %v", err)
	}
}

func TestProjectUploadUnattributedSlot(t *testing.T) {
	f := newLCDialogActionFixture(t, "unattributed", nil)
	ctx := t.Context()
	input := ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Timeline: "project-main", ClientMessageID: "mixed", Body: "[file: /another/upload/2026-12-27/other.png]\n[file: .mindfs/upload/2026-12-27/second.txt]"}
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil || len(msg.Attachments) != 1 || msg.Attachments[0].Order != 2 {
		t.Fatalf("%+v %v", msg, err)
	}
	root := f.store.root
	cap := lcVerifiedReadCap()
	cap.Adapter = "codex"
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	dir := filepath.Join(root.SharedMetaDir(), "upload/2026-12-27")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "second.txt"), []byte("second-file"), 0600); err != nil {
		t.Fatal(err)
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, spec := range req.Tools {
			if spec.Name != "router_read_attachment" {
				continue
			}
			if got, e := spec.Handler(ctx, []byte(`{"order":1}`)); e == nil || got != "" {
				t.Fatalf("substituted unknown slot: %s %v", got, e)
			}
			if got, e := spec.Handler(ctx, []byte(`{"order":2}`)); e != nil || !strings.Contains(got, "second-file") {
				t.Fatalf("lost valid file: %s %v", got, e)
			}
			f.svc.SetProjectDialogReadGrant(nil)
			if got, e := spec.Handler(ctx, []byte(`{"order":2}`)); e == nil || got != "" {
				t.Fatalf("read after revocation: %s %v", got, e)
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
		}
		return RouterAgentResult{}, errors.New("missing attachment reader")
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, msg, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	turn := &ProjectContextTurn{holder: f.rs, RootID: f.rootID, ProjectID: f.ref.ProjectID, ContextKey: ProjectMainContextKey, OwnerID: f.mainBinding(t).OwnerID, Ref: f.ref}
	rows, err := projectAttachments(ctx, turn, msg.Sequence, msg.ID, 0)
	if err != nil || len(rows) != 1 || len(rows[0].Items) != 1 || rows[0].Items[0].Order != 2 {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestProjectUploadPartialSnapshot(t *testing.T) {
	ctx := t.Context()
	f := newLCDialogActionFixture(t, "partial-proof", nil)
	base := filepath.Join(f.store.root.SharedMetaDir(), "upload/2026-12-27")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	first, second := filepath.Join(base, "first.txt"), filepath.Join(base, "second.txt")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(first, "one")
	input := ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Timeline: "project-main", ClientMessageID: "partial", Body: "[file: " + first + "]\n[file: " + second + "]"}
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, msg, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	binding := f.mainBinding(t)
	expected := map[int]string{1: uploadDigest([]byte("one")), 2: uploadDigest([]byte("two"))}
	bind := func() error { return f.store.BindLegacyUploadSnapshot(ctx, binding, msg.ID, expected) }
	if err = bind(); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("accepted missing file: %v", err)
	}
	write(second, "two")
	write(first, "replaced")
	expected[1] = uploadDigest([]byte("replaced"))
	if err = bind(); !errors.Is(err, ErrProjectInboxConflict) {
		t.Fatalf("rewrote first proof: %v", err)
	}
	write(first, "one")
	expected[1] = uploadDigest([]byte("one"))
	if err = bind(); err != nil {
		t.Fatalf("cannot complete partial snapshot: %v", err)
	}
	turn := &ProjectContextTurn{holder: f.rs, RootID: f.rootID, ProjectID: f.ref.ProjectID, ContextKey: ProjectMainContextKey, OwnerID: binding.OwnerID, Ref: f.ref}
	rows, err := projectAttachments(ctx, turn, msg.Sequence, msg.ID, 0)
	if err != nil || len(rows) != 1 || rows[0].digests[2] != expected[2] {
		t.Fatalf("incomplete: %+v %v", rows, err)
	}
	for _, change := range []string{"node_id='different'", "node_id=?,proof_json='',body_digest=''"} {
		args := []any{msg.ID}
		if strings.Contains(change, "?") {
			args = []any{binding.NodeID, msg.ID}
		}
		if _, err = f.store.db.ExecContext(ctx, "UPDATE project_upload_proofs SET "+change+" WHERE message_id=?", args...); err != nil {
			t.Fatal(err)
		}
		rows, err = projectAttachments(ctx, turn, msg.Sequence, msg.ID, 0)
		if err == nil && len(rows) != 0 {
			t.Fatalf("invalid proof exposed files: %+v", rows)
		}
	}
}
