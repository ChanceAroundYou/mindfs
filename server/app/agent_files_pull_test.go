package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"mindfs/internal/codexsync"
	"mindfs/server/internal/nodeinfo"
)

func TestManagedPullRequiresIndependentCredentials(t *testing.T) {
	a := &localAdmin{role: nodeinfo.RoleEdge}
	if err := pullManagedFiles(context.Background(), a, codexsync.Paths{}, func() error { t.Fatal("applied without credentials"); return nil }); err == nil {
		t.Fatal("missing relay credentials accepted")
	}
}

func TestTransferHTTPRejectsRedirect(t *testing.T) {
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer source.Close()
	_, err := (&localAdmin{}).transferHTTP(context.Background(), http.MethodGet, source.URL, "/", transferCredential{token: "test", instance: "node"}, nil, true, 1024)
	if err == nil || redirected {
		t.Fatalf("redirect followed: err=%v, redirected=%v", err, redirected)
	}
}

func TestManagedPullStagesRetriesAndProtectsLocalEdits(t *testing.T) {
	root := t.TempDir()
	p := codexsync.Paths{AgentsRoot: filepath.Join(root, "agents"), StateDir: filepath.Join(root, "state")}
	files := map[string]string{"AGENTS.md": "root instructions", "skills/a/SKILL.md": "first", "skills/b/SKILL.md": "second"}
	fail := true
	downloads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/control-sync/agent-files/manifest":
			hashes := map[string]string{}
			modes := map[string]bool{}
			for name, data := range files {
				sum := sha256.Sum256([]byte(data))
				hashes[name] = hex.EncodeToString(sum[:])
				modes[name] = false
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": hashes, "modes": modes})
		case "/api/control-sync/agent-files/content":
			downloads++
			name := r.URL.Query().Get("name")
			if fail && name == "skills/b/SKILL.md" {
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(files[name]))
		case "/api/control-sync/agent-files/receipt":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := &localAdmin{role: nodeinfo.RoleWorker, opts: StartOptions{Relay: &RelayOptions{PrimaryURL: srv.URL, InstanceID: "node", Token: "individual"}}}
	applied := 0
	run := func() error {
		return pullManagedFiles(context.Background(), a, p, func() error { applied++; return nil })
	}
	if err := run(); err == nil {
		t.Fatal("incomplete download accepted")
	}
	if applied != 0 {
		t.Fatal("applied incomplete snapshot")
	}
	if _, err := os.Stat(filepath.Join(p.AgentsRoot, "skills/a/SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("partial file written: %v", err)
	}
	fail = false
	if err := pullManagedFiles(context.Background(), a, p, func() error { return errors.New("render failed") }); err == nil {
		t.Fatal("failed apply accepted")
	}
	if codexsync.ManagedReady(p) {
		t.Fatal("failed apply marked ready")
	}
	if _, err := os.Stat(filepath.Join(p.AgentsRoot, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("failed apply left source in place: %v", err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if applied != 1 || !codexsync.ManagedReady(p) {
		t.Fatal("successful pull not applied")
	}
	path := filepath.Join(p.AgentsRoot, "skills/a/SKILL.md")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	previousDownloads := downloads
	if err := run(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if downloads != previousDownloads || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged file was downloaded or rewritten")
	}
	files["skills/a/SKILL.md"] = "new remote"
	if err := pullManagedFiles(context.Background(), a, p, func() error { return errors.New("apply failed") }); err == nil {
		t.Fatal("failed update applied")
	}
	previous, err := os.ReadFile(path)
	if err != nil || string(previous) != "first" {
		t.Fatalf("failed update was not rolled back: %q %v", previous, err)
	}
	if err := run(); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
	if err := os.WriteFile(path, []byte("local edit"), 0644); err != nil {
		t.Fatal(err)
	}
	files["skills/a/SKILL.md"] = "remote edit"
	if err := run(); err == nil {
		t.Fatal("local conflict accepted")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "local edit" {
		t.Fatalf("local edit lost: %q %v", data, err)
	}
	if applied != 3 {
		t.Fatal("conflict applied")
	}
	files = map[string]string{}
	if err := run(); err == nil {
		t.Fatal("empty manifest accepted")
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != "local edit" {
		t.Fatalf("empty manifest changed local file: %q %v", data, err)
	}
}

func TestManagedPullRecoversJournalWhileOffline(t *testing.T) {
	root := t.TempDir()
	p := codexsync.Paths{AgentsRoot: filepath.Join(root, "agents"), StateDir: filepath.Join(root, "state")}
	old := []byte("old instructions")
	next := []byte("new instructions")
	hash := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	oldEntry := map[string]any{"digest": hash(old), "exec": false}
	nextEntry := map[string]any{"digest": hash(next), "exec": false}
	if err := codexsync.ManagedWrite(p, "AGENTS.md", "", next); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	previous := map[string]any{"AGENTS.md": oldEntry}
	journal := map[string]any{"previous": previous, "target": map[string]any{"AGENTS.md": nextEntry}, "before": map[string][]byte{"AGENTS.md": old}}
	for name, value := range map[string]any{"managed-pull-baseline.json": previous, "managed-pull-journal.json": journal} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(p.StateDir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "offline", 503) }))
	defer srv.Close()
	a := &localAdmin{role: nodeinfo.RoleWorker, opts: StartOptions{Relay: &RelayOptions{PrimaryURL: srv.URL, InstanceID: "node", Token: "individual"}}}
	if err := pullManagedFiles(context.Background(), a, p, func() error { t.Fatal("applied while offline"); return nil }); err == nil {
		t.Fatal("offline pull succeeded")
	}
	got, err := codexsync.ManagedRead(p, "AGENTS.md")
	if err != nil || string(got) != string(old) {
		t.Fatalf("recovery: %q %v", got, err)
	}
	if _, err = os.Stat(filepath.Join(p.StateDir, "managed-pull-journal.json")); !os.IsNotExist(err) {
		t.Fatalf("journal retained after recovery: %v", err)
	}
}
