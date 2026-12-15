package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/app"
)

// G-ZK: local CLI token header removed — the CLI must NOT send
// X-MindFS-Local-CLI-Token even when MINDFS_ADDR is set (it still loads
// endpoint metadata for addressing). Old test asserted got==want where
// wantToken was always "" (EnsureLocalCLIEndpoint returns empty token),
// a false-green; this pins the real behavior: header absent.
func TestCLIDoesNotSendLocalTokenEvenWhenMINDFSAddrIsSet(t *testing.T) {
	var gotLocalToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mindfs/local/api/agent/whoami" {
			http.NotFound(w, r)
			return
		}
		gotLocalToken = r.Header.Get(localCLIHeaderName)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"node_name":"home","role":"chat"}`)
	}))
	defer srv.Close()

	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("MINDFS_CONFIG_DIR", filepath.Join(cfgHome, "mindfs"))
	listenAddr := strings.TrimPrefix(srv.URL, "http://")
	wantToken, err := app.EnsureLocalCLIEndpoint(listenAddr, "/mindfs", "home", false)
	if err != nil {
		t.Fatalf("EnsureLocalCLIEndpoint: %v", err)
	}
	t.Setenv("MINDFS_ADDR", srv.URL+"/mindfs")

	var stdout, stderr bytes.Buffer
	handled, err := runAgentCLICommandWithStreams([]string{"whoami"}, &stdout, &stderr, "", "", "", false)
	if !handled || err != nil {
		t.Fatalf("whoami handled=%v err=%v stderr=%q", handled, err, stderr.String())
	}
	if gotLocalToken != "" {
		t.Fatalf("X-MindFS-Local-CLI-Token must not be sent, got %q (endpoint token %q)", gotLocalToken, wantToken)
	}
}

// Review Focus #1 CLI side: shared-process harnesses (Codex/ACP) pass
// --caller-token either before or after the subcommand.
func TestCLICallerTokenFlagBeforeAndAfterSubcommand(t *testing.T) {
	var gotTokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTokens = append(gotTokens, r.Header.Get(callerTokenHeaderName))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"node_name":"home","role":"worker"}`)
	}))
	defer srv.Close()

	cases := [][]string{
		{"--caller-token", "tok-before", "whoami"},
		{"whoami", "--caller-token", "tok-after"},
		{"--caller-token=tok-eq", "whoami", "--json"},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		handled, err := runAgentCLICommandWithStreams(args, &stdout, &stderr, srv.URL, "ltok", "", false)
		if !handled || err != nil {
			t.Fatalf("%v: handled=%v err=%v stderr=%q", args, handled, err, stderr.String())
		}
	}
	want := []string{"tok-before", "tok-after", "tok-eq"}
	if strings.Join(gotTokens, ",") != strings.Join(want, ",") {
		t.Fatalf("caller tokens = %v, want %v", gotTokens, want)
	}

	// Leading global flags must NOT hijack legacy daemon flags/args.
	for _, legacy := range [][]string{
		{"--status"},
		{"-addr", ":9000", "/tmp/repo"},
		{"--caller-token", "tok", "myroot", "-task", "12"},
	} {
		if _, _, handled := splitAgentCLIVerb(legacy); handled {
			t.Fatalf("legacy %v must not be handled by agent CLI", legacy)
		}
	}
}

func TestCLINodeInfoAndUnknownSubcommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"id":"home","name":"home","role":"controller"},{"id":"n2","name":"pc-wsl","role":"worker","remote":true,"relayUrl":"https://home/mindfs/relay/pc-wsl"}]`)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	_, err := runAgentCLICommandWithStreams([]string{"node", "info", "pc-wsl"}, &stdout, &stderr, srv.URL, "ltok", "", false)
	if err != nil {
		t.Fatalf("node info pc-wsl err=%v stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"pc-wsl"`) || strings.Contains(stdout.String(), `"home"`) {
		t.Fatalf("node info pc-wsl stdout = %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"node", "bogus"}, &stdout, &stderr, srv.URL, "ltok", "", false)
	if ExitCodeOf(err) != exitUsage {
		t.Fatalf("node bogus exit = %d, want 2 (err=%v)", ExitCodeOf(err), err)
	}
}

func TestCLIRootAddRemoveAndNodeQuery(t *testing.T) {
	var seen []string
	var lastLocalHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+strings.TrimSpace(string(body)))
		lastLocalHeader = r.Header.Get("X-MindFS-Local")
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, `[{"id":"mindfs","name":"mindfs","root_path":"/repos/mindfs"}]`)
		default:
			_, _ = io.WriteString(w, `{"id":"proj","name":"proj","root_path":"/tmp/proj"}`)
		}
	}))
	defer srv.Close()

	for _, args := range [][]string{
		{"root", "list", "--node", "pc-wsl"},
		{"root", "add", "/tmp/proj"},
		{"root", "remove", "/tmp/proj"},
	} {
		var stdout, stderr bytes.Buffer
		if _, err := runAgentCLICommandWithStreams(args, &stdout, &stderr, srv.URL, "ltok", "", false); err != nil {
			t.Fatalf("%v err=%v stderr=%q", args, err, stderr.String())
		}
	}
	if lastLocalHeader != "1" {
		t.Fatalf("X-MindFS-Local = %q, want 1", lastLocalHeader)
	}
	if len(seen) != 3 ||
		!strings.HasPrefix(seen[0], "GET /local/api/agent/roots?node=pc-wsl") ||
		!strings.Contains(seen[1], `POST /local/api/agent/roots {"root":"/tmp/proj"}`) ||
		!strings.Contains(seen[2], `DELETE /local/api/agent/roots {"root":"/tmp/proj"}`) {
		t.Fatalf("unexpected root calls: %#v", seen)
	}

	var stdout, stderr bytes.Buffer
	_, err := runAgentCLICommandWithStreams([]string{"root", "bogus"}, &stdout, &stderr, srv.URL, "ltok", "", false)
	if ExitCodeOf(err) != exitUsage {
		t.Fatalf("root bogus exit = %d, want 2", ExitCodeOf(err))
	}
}

func TestCLISkillSyncAndUsageExitCode(t *testing.T) {
	targetDir := filepath.Join(t.TempDir(), "harness-skills")
	var stdout, stderr bytes.Buffer
	_, err := runAgentCLICommandWithStreams([]string{"skill", "sync", "--dir", targetDir}, &stdout, &stderr, "", "", "", false)
	if err != nil {
		t.Fatalf("skill sync err=%v stderr=%q", err, stderr.String())
	}
	if _, statErr := os.Stat(filepath.Join(targetDir, "mindfs-core.md")); statErr != nil {
		t.Fatalf("skill sync did not write mindfs-core.md: %v", statErr)
	}

	for _, args := range [][]string{{"skill"}, {"skill", "show"}} {
		stdout.Reset()
		stderr.Reset()
		_, err := runAgentCLICommandWithStreams(args, &stdout, &stderr, "", "", "", false)
		if ExitCodeOf(err) != exitUsage {
			t.Fatalf("%v exit = %d, want 2", args, ExitCodeOf(err))
		}
	}
}

func TestCLIReadOnlyAddrFallbackAndWriteRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/health":
			_, _ = io.WriteString(w, `{"ok":true,"role":"controller","version":"v1.2.3"}`)
		case "/api/nodes":
			_, _ = io.WriteString(w, `[{"id":"home","name":"home","role":"controller"}]`)
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"local only"}`)
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	_, err := runAgentCLICommandWithStreams([]string{"status", "--addr", srv.URL}, &stdout, &stderr, "", "", "", false)
	if err != nil || !strings.Contains(stdout.String(), "v1.2.3") {
		t.Fatalf("status --addr err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"node", "list", "--addr", srv.URL}, &stdout, &stderr, "", "", "", false)
	if err != nil || !strings.Contains(stdout.String(), `"home"`) {
		t.Fatalf("node list --addr err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	_, err = runAgentCLICommandWithStreams([]string{"root", "add", "/tmp/x", "--addr", srv.URL}, &stdout, &stderr, "", "", "", false)
	if ExitCodeOf(err) != exitUsage {
		t.Fatalf("root add --addr exit = %d, want 2 (err=%v)", ExitCodeOf(err), err)
	}
}

func TestCLIDoReturnsNonZeroExitCodeOnHTTP4xxAndRaceFreeDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"caller_token_expired"}`)
			return
		}
		_, _ = io.WriteString(w, `{"node_name":"home","role":"chat"}`)
	}))
	defer srv.Close()

	c := &agentCLIClient{baseURL: srv.URL, localToken: "ltok", http: &http.Client{Timeout: 5 * time.Second}}
	code, err := c.Do(context.Background(), http.MethodGet, "/fail", nil, nil)
	if err == nil || code != exitRuntime {
		t.Fatalf("Do(/fail) = (%d, %v), want (1, err)", code, err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		tty := i%2 == 0
		go func(isTTY bool) {
			defer wg.Done()
			var stdout, stderr bytes.Buffer
			args := []string{"whoami"}
			if isTTY {
				args = append(args, "--json")
			}
			_, err := runAgentCLICommandWithStreams(args, &stdout, &stderr, srv.URL, "ltok", "ctok", isTTY)
			if err != nil {
				t.Errorf("concurrent dispatch err=%v", err)
				return
			}
			var decoded map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
				t.Errorf("concurrent JSON output invalid: %q (%v)", stdout.String(), err)
			}
		}(tty)
	}
	wg.Wait()
}
