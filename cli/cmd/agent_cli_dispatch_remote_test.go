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
