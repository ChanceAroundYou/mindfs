//go:build linux

package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

// Run only in a loopback-only network namespace with a clean environment.
func TestGuidanceRealClaudeAdapterIsolated(t *testing.T) {
	binary := os.Getenv("MINDFS_ISOLATED_CLAUDE_BINARY")
	if binary == "" {
		t.Skip("requires isolated real Claude fixture")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback == 0 {
			t.Fatal("requires loopback-only namespace")
		}
	}
	root := t.TempDir()
	fixtureFile := root + "/fixture.txt"
	if err := syscall.Mkfifo(fixtureFile, 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var requests []string
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/messages" {
			w.WriteHeader(http.StatusOK)
			return
		}
		var request struct {
			Tools []json.RawMessage `json:"tools"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		if len(request.Tools) == 0 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"title\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"fixture\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"fixture\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		mu.Lock()
		requests = append(requests, string(body))
		n := len(requests)
		mu.Unlock()
		t.Logf("model request %d", n)
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(event, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data) }
		emit("message_start", `{"type":"message_start","message":{"id":"msg_fixture","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`)
		if n == 1 {
			emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_fixture_123","name":"Read","input":{}}}`)
			input, _ := json.Marshal(map[string]string{"file_path": fixtureFile})
			delta, _ := json.Marshal(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": string(input)}})
			emit("content_block_delta", string(delta))
			emit("content_block_stop", `{"type":"content_block_stop","index":0}`)
			emit("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":10}}`)
		} else {
			emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
			emit("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"fixture done"}}`)
			emit("content_block_stop", `{"type":"content_block_stop","index":0}`)
			emit("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":10}}`)
		}
		emit("message_stop", `{"type":"message_stop"}`)
	})}
	go server.Serve(ln)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sess, err := NewRuntime().OpenSession(ctx, OpenOptions{SessionKey: "fixture", RootPath: root, ConfigDir: root, Command: binary, Env: map[string]string{"HOME": root, "CLAUDE_CONFIG_DIR": root, "PATH": "/usr/bin:/bin", "ANTHROPIC_BASE_URL": "http://" + ln.Addr().String(), "ANTHROPIC_API_KEY": "fixture-only", "NO_PROXY": "*", "DISABLE_TELEMETRY": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	s := sess.(*session)
	done := make(chan error, 1)
	go func() { done <- s.SendMessage(types.WithPromptTurnID(ctx, "fixture-turn"), "Read fixture.txt") }()
	var target func(context.Context, string) (types.SteerReceipt, error)
	for target == nil {
		id, candidate := s.ChatSteerTarget()
		if candidate != nil {
			if id != "fixture-turn" {
				t.Fatal(id)
			}
			target = candidate
			break
		}
		select {
		case err := <-done:
			t.Fatalf("turn ended before tool window: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	receipt := make(chan types.SteerReceipt, 1)
	go func() {
		r, err := target(ctx, "fixture guidance marker")
		if err != nil {
			t.Errorf("target: %v", err)
		}
		receipt <- r
	}()
	for {
		s.turnMu.Lock()
		registered := s.chatTicket != nil
		s.turnMu.Unlock()
		if registered {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	for {
		fd, openErr := syscall.Open(fixtureFile, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if openErr == nil {
			f := os.NewFile(uintptr(fd), fixtureFile)
			_, writeErr := f.WriteString("safe fixture contents\n")
			closeErr := f.Close()
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			if closeErr != nil {
				t.Fatal(closeErr)
			}
			break
		}
		if openErr != syscall.ENXIO {
			t.Fatal(openErr)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-done:
			t.Fatalf("turn ended before tool read: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	select {
	case r := <-receipt:
		if r != types.SteerReceiptSent {
			t.Fatalf("receipt %s", r)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 || !strings.Contains(requests[1], "fixture guidance marker") || strings.Count(requests[1], "Read fixture.txt") != 1 {
		t.Fatalf("unexpected model requests: %d", len(requests))
	}
}
