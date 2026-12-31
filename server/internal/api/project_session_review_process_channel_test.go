package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/internal/sessionipc"
	"mindfs/server/internal/agentgw"
)

// The script consumes the actual steer. The test controls only when it tries
// to reply; neither request ID nor recipient is supplied by the controller.
const reviewWorkerScript = `#!/usr/bin/env python3
import json, os, re, subprocess, sys, threading, time
prefix = os.environ["FIXTURE_PREFIX"]
def reply_loop(request):
    while True:
        try:
            with open(prefix + ".command") as f: mode = f.read()
            os.unlink(prefix + ".command")
        except FileNotFoundError:
            time.sleep(.01)
            continue
        env = dict(os.environ, MINDFS_REVIEW_REPLY_REQUEST=request, MINDFS_REVIEW_REPLY_MODE=mode)
        p = subprocess.run([os.environ["TEST_BINARY"], "-test.run=^TestReviewWorkerChannelReply$"], env=env, capture_output=True, text=True)
        with open(prefix + ".response.tmp", "w") as f:
            f.write(p.stdout.splitlines()[0] if p.returncode == 0 and p.stdout else json.dumps({"code":500,"body":p.stdout+p.stderr}))
        os.replace(prefix + ".response.tmp", prefix + ".response")
count = 0
for line in sys.stdin:
    m = json.loads(line)
    if m.get("type") == "control_request":
        print(json.dumps({"type":"control_response", "response":{"subtype":"success", "request_id":m["request_id"], "response":{}}}), flush=True)
    elif m.get("type") == "user":
        count += 1
        with open(prefix + (".started" if count == 1 else ".seen"), "a") as f: f.write(line)
        if count == 2:
            match = re.search(r"mindfs project review-reply --request (psr:[0-9a-f]+)", line)
            if match: threading.Thread(target=reply_loop, args=(match.group(1),), daemon=True).start()
`

type reviewWorkerChannel struct {
	address  string
	server   *http.Server
	channels *agentgw.SessionChannels
}

func newReviewWorkerChannel(t *testing.T, h *HTTPHandler) *reviewWorkerChannel {
	t.Helper()
	l, err := sessionipc.Listen()
	if err != nil {
		t.Fatalf("listen for managed worker: %v", err)
	}
	channels := agentgw.NewSessionChannels(l.Addr().String())
	channels.Receipts, err = agentgw.OpenReceipts(filepath.Join(t.TempDir(), "channel-receipts.db"))
	if err != nil {
		t.Fatalf("open channel receipts: %v", err)
	}
	server := NewSessionChannelServer(channels, h.Routes())
	go server.Serve(l)
	return &reviewWorkerChannel{address: l.Addr().String(), server: server, channels: channels}
}

func (c *reviewWorkerChannel) close() {
	_ = c.server.Close()
	_ = c.channels.Receipts.Close()
}

func (c *reviewWorkerChannel) bind(t *testing.T, caller agentgw.CallerIdentity, active func() bool, worker any) {
	t.Helper()
	process, ok := worker.(interface{ ProcessID() int })
	if !ok || process.ProcessID() <= 0 {
		t.Fatal("worker process unavailable")
	}
	end := c.channels.BindWorker(caller, process.ProcessID, active)
	t.Cleanup(end)
}

type reviewWorkerResponse struct {
	Code int    `json:"code"`
	Body string `json:"body"`
}

// Runs as a descendant of the scripted SDK process; the channel server
// resolves the process ancestry and validates the current worker binding.
func TestReviewWorkerChannelReply(t *testing.T) {
	request := os.Getenv("MINDFS_REVIEW_REPLY_REQUEST")
	if request == "" {
		t.Skip("worker subprocess helper")
	}
	client, err := sessionipc.Client(os.Getenv(sessionipc.Env))
	if err != nil {
		t.Fatal(err)
	}
	reply := "fixture reply"
	if os.Getenv("MINDFS_REVIEW_REPLY_MODE") == "different" {
		reply = "different reply"
	}
	body, _ := json.Marshal(map[string]string{"request_id": request, "reply": reply})
	req, err := http.NewRequest(http.MethodPost, "http://localhost/local/api/agent/project-session-review/reply", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(localHeaderName, localHeaderValue)
	req.Header.Set(requestIDHeader, fmt.Sprintf("worker-reply-%d", os.Getpid()))
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewEncoder(os.Stdout).Encode(reviewWorkerResponse{Code: response.StatusCode, Body: string(data)})
}

func triggerReviewWorkerReply(w http.ResponseWriter, r *http.Request, prefix string) {
	mode, err := io.ReadAll(io.LimitReader(r.Body, 32))
	if err != nil || (string(mode) != "same" && string(mode) != "different") {
		http.Error(w, "invalid trigger", http.StatusBadRequest)
		return
	}
	if err := os.WriteFile(prefix+".command.tmp", mode, 0600); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if err := os.Rename(prefix+".command.tmp", prefix+".command"); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(prefix + ".response")
		if err == nil {
			_ = os.Remove(prefix + ".response")
			var result reviewWorkerResponse
			if json.Unmarshal(data, &result) != nil || result.Code < 100 {
				http.Error(w, fmt.Sprintf("bad worker response: %s", data), 500)
				return
			}
			w.WriteHeader(result.Code)
			_, _ = io.Copy(w, strings.NewReader(result.Body))
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	http.Error(w, "worker response timeout", 504)
}
