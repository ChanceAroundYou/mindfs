package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/fanwenlin/codex-go-sdk/codex"
	"mindfs/server/internal/agent/types"
)

// Run explicitly inside an isolated network namespace with loopback enabled.
func TestChatSteerRealCodexIsolated(t *testing.T) {
	binary := os.Getenv("MINDFS_ISOLATED_CODEX_BINARY")
	if binary == "" {
		t.Skip("requires isolated real codex fixture")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback == 0 {
			t.Fatal("fixture requires a loopback-only network namespace")
		}
	}
	root := t.TempDir()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp-fixture\"}}\n\n")
		w.(http.Flusher).Flush()
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-fixture\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	defer close(release)
	config := fmt.Sprintf("model_provider = \"fixture\"\nmodel = \"gpt-5.4\"\nweb_search = \"disabled\"\n[model_providers.fixture]\nname = \"fixture\"\nbase_url = %q\nwire_api = \"responses\"\nrequest_max_retries = 0\nstream_max_retries = 0\n", "http://"+ln.Addr().String())
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	client := newClient(OpenOptions{Command: binary, Env: map[string]string{"HOME": root, "CODEX_HOME": root, "PATH": "/usr/bin:/bin", "NO_PROXY": "*"}})
	defer client.Close()
	s := &session{client: client, thread: client.StartThread(sdk.ThreadOptions{WorkingDirectory: root})}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.SendMessage(types.WithPromptTurnID(ctx, "fixture-mindfs-turn"), "Say hello") }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("turn ended before upstream: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var steer func(context.Context, string) (types.SteerReceipt, error)
	for steer == nil {
		id, candidate := s.ChatSteerTarget()
		if candidate != nil {
			if id != "fixture-mindfs-turn" {
				t.Fatal(id)
			}
			steer = candidate
			break
		}
		select {
		case err := <-done:
			t.Fatalf("turn ended before target: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	receipt, err := steer(ctx, "Additional fixture instruction")
	if err != nil || receipt != types.SteerReceiptConfirmed {
		t.Fatalf("steer: %s %v", receipt, err)
	}
	s.steerMu.Lock()
	target := s.chatTurn
	threadID := target.threadID
	rpc := target.rpc
	s.steerMu.Unlock()
	_, err = rpc(ctx, "turn/steer", map[string]any{"threadId": threadID, "expectedTurnId": "incorrect-fixture-turn", "input": []map[string]string{{"type": "text", "text": "mismatch"}}})
	var rpcErr *sdk.RPCError
	if err == nil || !errors.As(err, &rpcErr) {
		t.Fatalf("expected explicit native rejection, got %v", err)
	}
	t.Logf("real codex mismatch: code=%d message=%q", rpcErr.Code, rpcErr.Message)
}
