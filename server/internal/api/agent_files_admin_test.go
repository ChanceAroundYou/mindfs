package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/internal/codexsync"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/testutil"
)

func managedAgentAdminRequest(method, target, body string, direct bool) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = "localhost"
	if direct {
		req.RemoteAddr = "127.0.0.1:43210"
	} else {
		req.RemoteAddr = "192.0.2.44:43210"
	}
	if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(localHeaderName, localHeaderValue)
	}
	return req
}

func setupManagedAgentAdmin(t *testing.T) codexsync.Paths {
	t.Helper()
	home := t.TempDir()
	testutil.IsolateUserDirs(t, home)
	root := filepath.Join(home, "managed-agents")
	t.Setenv("AGENTS_ROOT", root)
	paths, err := codexsync.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(paths.AgentsRoot, "skills", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.AgentsRoot, "skills", "demo", "SKILL.md"), []byte("---\nname: demo\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := codexsync.MarkManagedReady(paths); err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestManagedAgentFileAdminRemoteListAndDirectEdit(t *testing.T) {
	paths := setupManagedAgentAdmin(t)
	receiptDir := filepath.Join(paths.StateDir, "managed-receipts")
	if err := os.MkdirAll(receiptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(receiptDir, "edge.json"), []byte(`{"instance_id":"edge-a","state":"synced","at":"now"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{NodeRole: nodeinfo.RoleController}
	list := httptest.NewRecorder()
	h.handleManagedAgentFilesList(list, managedAgentAdminRequest(http.MethodGet, "/api/control-plane/agents", "", false))
	if list.Code != http.StatusOK {
		t.Fatalf("remote list status=%d body=%s", list.Code, list.Body.String())
	}
	var listed struct {
		Files    []string              `json:"files"`
		Receipts []managedAgentReceipt `json:"receipts"`
		CanEdit  bool                  `json:"can_edit"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Files) != 1 || listed.Files[0] != "skills/demo/SKILL.md" || len(listed.Receipts) != 1 || listed.CanEdit {
		t.Fatalf("unexpected remote metadata: %+v", listed)
	}
	get := httptest.NewRecorder()
	h.handleManagedAgentFileGet(get, managedAgentAdminRequest(http.MethodGet, "/api/control-plane/agents/file?name=skills%2Fdemo%2FSKILL.md", "", false))
	if get.Code != http.StatusForbidden {
		t.Fatalf("remote file body read status=%d", get.Code)
	}
	put := httptest.NewRecorder()
	h.handleManagedAgentFilePut(put, managedAgentAdminRequest(http.MethodPut, "/api/control-plane/agents/file", `{"name":"skills/demo/SKILL.md","base_sha256":"`+managedAdminDigest([]byte("---\nname: demo\n---\nbody\n"))+`","content":"---\nname: demo\n---\nupdated\n"}`, true))
	if put.Code != http.StatusAccepted {
		t.Fatalf("direct save status=%d body=%s", put.Code, put.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(paths.AgentsRoot, "skills", "demo", "SKILL.md"))
	if err != nil || !strings.Contains(string(got), "updated") {
		t.Fatalf("saved file = %q, %v", got, err)
	}
}

func managedAdminDigest(payload []byte) string {
	hash := sha256.Sum256(payload)
	return hex.EncodeToString(hash[:])
}

func TestManagedAgentFileAdminRejectsUnreadyAndUnsafePatch(t *testing.T) {
	home := t.TempDir()
	testutil.IsolateUserDirs(t, home)
	t.Setenv("AGENTS_ROOT", filepath.Join(home, "managed-agents"))
	paths, err := codexsync.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.AgentsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{NodeRole: nodeinfo.RoleController}
	request := managedAgentAdminRequest(http.MethodPut, "/api/control-plane/agents/file", `{"name":"skills/new/SKILL.md","base_sha256":"","content":"---\nname: new\n---\n"}`, true)
	if rec := httptest.NewRecorder(); func() bool { h.handleManagedAgentFilePut(rec, request); return rec.Code == http.StatusConflict }() == false {
		t.Fatalf("unready save status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := codexsync.MarkManagedReady(paths); err != nil {
		t.Fatal(err)
	}
	badPatch := managedAgentAdminRequest(http.MethodPut, "/api/control-plane/agents/file", `{"name":"codex/AGENTS.md","base_sha256":"","content":"no marker"}`, true)
	if rec := httptest.NewRecorder(); func() bool { h.handleManagedAgentFilePut(rec, badPatch); return rec.Code == http.StatusBadRequest }() == false {
		t.Fatalf("bad patch status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestManagedSkillEditorNameCollisionPolicy(t *testing.T) {
	home := t.TempDir()
	testutil.IsolateUserDirs(t, home)
	root := filepath.Join(home, "managed-agents")
	t.Setenv("AGENTS_ROOT", root)
	paths, err := codexsync.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "codex", "skills", "same"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "codex", "skills", "same", "SKILL.md"), []byte("---\nname: same\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateManagedAgentEditorContent(paths, "skills/same/SKILL.md", "---\nname: same\n---\n"); err == nil {
		t.Fatal("shared skill was allowed to collide with Codex skill")
	}
	if err := validateManagedAgentEditorContent(paths, "claude/skills/same/SKILL.md", "---\nname: same\n---\n"); err != nil {
		t.Fatalf("Claude skill overlay should be allowed: %v", err)
	}
}
