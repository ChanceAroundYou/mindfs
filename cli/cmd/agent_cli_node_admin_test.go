package main

import (
	"bytes"
	"fmt"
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
