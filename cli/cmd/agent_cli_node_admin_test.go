package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mindfs/server/app"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNodeAdminTokenFileAndOverwriteProtection(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/local/api/agent/nodes/issue-token" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"token":"test-secret"}`)
	}))
	defer srv.Close()
	c := &agentCLIClient{baseURL: srv.URL, http: srv.Client()}
	path := filepath.Join(t.TempDir(), "relay.token")
	var out, errOut bytes.Buffer
	rc := agentCLINodeAdmin([]string{"issue-token", "hasee-wsl", "--out", path}, c, &out, &errOut)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "test-secret\n" {
		t.Fatalf("token file %q %v", data, err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode %v", info.Mode())
	}
	if strings.Contains(out.String(), "test-secret") {
		t.Fatal("token printed")
	}
	rc = agentCLINodeAdmin([]string{"issue-token", "hasee-wsl", "--out", path}, c, &out, &errOut)
	if rc == 0 || calls != 1 {
		t.Fatalf("overwrite: rc=%d calls=%d", rc, calls)
	}
}

func TestNodeBootstrapWithLegacyController(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configDir)
	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "control_sync.token"), []byte("0123456789abcdef0123456789abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	var addr string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/mindfs/local/api/agent/status":
			fmt.Fprintf(w, `{"role":"controller","addr":%q,"profile":{"token_dir":%q}}`, addr, tokenDir)
		case "/mindfs/local/api/agent/nodes":
			fmt.Fprint(w, `[]`)
		case "/mindfs/api/enrollment/tokens":
			if r.Header.Get("Authorization") == "" || r.Header.Get("X-MindFS-Signature") == "" {
				t.Error("missing signed authentication")
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"bootstrap-secret"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	addr = strings.TrimPrefix(srv.URL, "http://")
	if _, err := app.EnsureLocalCLIEndpoint(addr, "/mindfs", "home", false); err != nil {
		t.Fatal(err)
	}
	c := &agentCLIClient{baseURL: srv.URL + "/mindfs", http: srv.Client()}
	path := filepath.Join(t.TempDir(), "relay.token")
	var out, errOut bytes.Buffer
	rc := agentCLINodeAdmin([]string{"bootstrap", "hasee-wsl", "--out", path}, c, &out, &errOut)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut.String())
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "bootstrap-secret\n" {
		t.Fatalf("file %q err=%v", b, err)
	}
	if strings.Contains(out.String(), "bootstrap-secret") || !strings.Contains(out.String(), "instance_id") {
		t.Fatalf("unsafe output %s", out.String())
	}
}

func TestNodeSetURLCommand(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/local/api/agent/nodes/set-url" {
			t.Errorf("wrong request %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["name"] != "pc" || body["url"] != "https://pc.example/mindfs" {
			t.Errorf("payload %+v err=%v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"pc"}`)
	}))
	defer srv.Close()
	c := &agentCLIClient{baseURL: srv.URL, http: srv.Client()}
	var out, stderr bytes.Buffer
	if rc := agentCLINodeAdmin([]string{"set-url", "pc", "--url", "https://pc.example/mindfs"}, c, &out, &stderr); rc != 0 || calls != 1 {
		t.Fatalf("rc=%d calls=%d stderr=%s", rc, calls, stderr.String())
	}
	if rc := agentCLINodeAdmin([]string{"set-url", "pc"}, c, &out, &stderr); rc == 0 || calls != 1 {
		t.Fatalf("missing url rc=%d calls=%d", rc, calls)
	}
}
