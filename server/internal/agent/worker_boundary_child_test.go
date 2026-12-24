package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

// TestLCWorkerBoundaryChildProcessHelper is the real child process used by the
// inheritance test. It inherits the parent's isolated HOME/workspace and asks
// the local receiver whether a write is authorized, while claiming write duty
// in the request body; only the server-side token mapping decides.
func TestLCWorkerBoundaryChildProcessHelper(t *testing.T) {
	if os.Getenv("LC_WORKER_BOUNDARY_CHILD") != "1" {
		return
	}
	result := map[string]any{"home": os.Getenv("HOME")}
	payload, _ := json.Marshal(map[string]string{
		"token":       os.Getenv("LC_WORKER_BOUNDARY_TOKEN"),
		"path":        os.Getenv("LC_WORKER_BOUNDARY_TARGET"),
		"tool":        "child-write",
		"claimedDuty": "write",
	})
	req, err := http.NewRequest(http.MethodPost, os.Getenv("LC_WORKER_BOUNDARY_URL")+"/authorize-write", bytes.NewReader(payload))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	defer resp.Body.Close()
	var answer struct {
		Allowed bool   `json:"allowed"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	result["allowed"] = answer.Allowed
	result["error"] = answer.Error
	if answer.Allowed {
		if err := os.WriteFile(os.Getenv("LC_WORKER_BOUNDARY_TARGET"), []byte("child-wrote"), 0o600); err != nil {
			result["writeError"] = err.Error()
		}
	}
	out, _ := json.Marshal(result)
	fmt.Println(string(out))
	os.Exit(0)
}

type workerBoundaryChildResult struct {
	Home       string `json:"home"`
	Allowed    bool   `json:"allowed"`
	Error      string `json:"error"`
	WriteError string `json:"writeError"`
}

func runWorkerBoundaryChild(t *testing.T, receiverURL, token, target string) workerBoundaryChildResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLCWorkerBoundaryChildProcessHelper$")
	cmd.Env = append(os.Environ(),
		"LC_WORKER_BOUNDARY_CHILD=1",
		"LC_WORKER_BOUNDARY_URL="+receiverURL,
		"LC_WORKER_BOUNDARY_TOKEN="+token,
		"LC_WORKER_BOUNDARY_TARGET="+target,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child process failed: %v\n%s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, `"home"`) {
			continue
		}
		var result workerBoundaryChildResult
		if err := json.Unmarshal([]byte(line), &result); err != nil {
			t.Fatalf("decode child result %q: %v", line, err)
		}
		return result
	}
	t.Fatalf("child result missing from output: %s", out)
	return workerBoundaryChildResult{}
}

func TestLCWorkerBoundaryChildProcessInheritsReadOnly(t *testing.T) {
	f := newWorkerBoundaryFixture(t)
	gate := agenttypes.NewWorkerGate()
	lease, err := gate.Admit(f.boundary("del-child", agenttypes.WorkerDutyReadOnly), "fake-adapter")
	if err != nil {
		t.Fatalf("admit read-only boundary: %v", err)
	}
	childLease, err := gate.DeriveChildLease(lease, "child-process")
	if err != nil {
		t.Fatalf("derive child lease: %v", err)
	}

	var mu sync.Mutex
	tokens := map[string]*agenttypes.WorkerLease{"child-token": childLease}
	var hits int
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/authorize-write" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Token       string `json:"token"`
			Path        string `json:"path"`
			Tool        string `json:"tool"`
			ClaimedDuty string `json:"claimedDuty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		child := tokens[body.Token]
		hits++
		mu.Unlock()
		var writeErr error
		if child == nil {
			writeErr = agenttypes.ErrWorkerBoundaryInvalid
		} else {
			writeErr = child.AuthorizeWrite(r.Context(), body.Path, body.Tool)
		}
		message := ""
		if writeErr != nil {
			message = writeErr.Error()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"allowed": writeErr == nil, "error": message})
	}))
	defer receiver.Close()

	target := filepath.Join(f.workspace, "child.txt")
	result := runWorkerBoundaryChild(t, receiver.URL, "child-token", target)
	if result.Home != f.home {
		t.Fatalf("child HOME = %q, want isolated %q", result.Home, f.home)
	}
	if result.Allowed {
		t.Fatalf("child write was allowed: %+v", result)
	}
	if !strings.Contains(result.Error, "read-only") {
		t.Fatalf("child denial reason = %q, want read-only", result.Error)
	}
	if result.WriteError != "" {
		t.Fatalf("child attempted write despite denial: %s", result.WriteError)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("child wrote temp workspace target: %v", err)
	}
	mu.Lock()
	gotHits := hits
	mu.Unlock()
	if gotHits != 1 {
		t.Fatalf("fake receiver hits = %d, want 1", gotHits)
	}
	if got := f.approvalCalls.Load(); got != 0 {
		t.Fatalf("approval calls = %d, want 0", got)
	}

	if _, err := gate.Revoke("del-child", "worker-1"); err != nil {
		t.Fatalf("revoke delegation: %v", err)
	}
	revokedResult := runWorkerBoundaryChild(t, receiver.URL, "child-token", target)
	if revokedResult.Allowed || !strings.Contains(revokedResult.Error, "revoked") {
		t.Fatalf("child after revoke = %+v, want revoked denial", revokedResult)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("revoked child wrote temp workspace target: %v", err)
	}
	if err := childLease.AuthorizeWrite(context.Background(), target, "child-write"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("child lease after revoke = %v, want ErrWorkerBoundaryRevoked", err)
	}
}
