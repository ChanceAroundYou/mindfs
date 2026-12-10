package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDispatchRemotePrintsReceiptAndExitCode(t *testing.T) {
	var gotNode, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotNode = r.URL.Query().Get("node")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exit_code":7,"status":"node_unreachable","error":"dial failed","executed_on":"wsl","origin_node":"home","transport":"node"}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := agentCLIRunDispatchRemote(agentCLIGlobals{node: "wsl"}, "wsl",
		[]string{"claude", "claude-sonnet-5", "pong"}, srv.URL, "", "", false, &stdout, &stderr)
	if code != 7 {
		t.Fatalf("exit = %d, want 7 (stderr %s)", code, stderr.String())
	}
	if gotPath != "/local/api/agent/dispatch" || gotNode != "wsl" {
		t.Fatalf("path=%q node=%q", gotPath, gotNode)
	}
	if gotBody["harness"] != "claude" || gotBody["model"] != "claude-sonnet-5" || gotBody["prompt"] != "pong" {
		t.Fatalf("unexpected body: %+v", gotBody)
	}
	if !strings.Contains(stdout.String(), `"node_unreachable"`) {
		t.Fatalf("receipt not printed: %s", stdout.String())
	}
}

func TestDispatchRemoteUsageErrorDoesNotCallDaemon(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := agentCLIRunDispatchRemote(agentCLIGlobals{node: "wsl"}, "wsl",
		[]string{"claude", "claude-sonnet-5"}, srv.URL, "", "", false, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if called {
		t.Fatal("daemon must not be called for a usage error")
	}
	if !strings.Contains(stderr.String(), "Usage") {
		t.Fatalf("usage not printed: %s", stderr.String())
	}
}

func TestDispatchWithoutNodeUsesLocalDaemon(t *testing.T) {
	var gotNode string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotNode = r.URL.Query().Get("node")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exit_code":0,"status":"ok","harness":"mindfs"}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := agentCLIRunDispatch(agentCLIGlobals{}, []string{"mindfs", "haiku", "hello"},
		srv.URL, "", "", false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr %s)", code, stderr.String())
	}
	if gotNode != "local" {
		t.Fatalf("node = %q, want local", gotNode)
	}
	if wd, _ := gotBody["work_dir"].(string); strings.TrimSpace(wd) == "" {
		t.Fatalf("local dispatch must carry the working directory: %+v", gotBody)
	}
	if gotBody["harness"] != "mindfs" || gotBody["model"] != "haiku" || gotBody["prompt"] != "hello" {
		t.Fatalf("unexpected body: %+v", gotBody)
	}
	if !strings.Contains(stdout.String(), `"ok"`) {
		t.Fatalf("receipt not printed: %s", stdout.String())
	}
}
