package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"mindfs/internal/sessionipc"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

// Run the real CLI if supplied by the integration job. Otherwise the child
// exercises its exact transport against the same server, without a Go build.
func TestSDKChannelCLI(t *testing.T) {
	if os.Getenv("MINDFS_TEST_SDK_CHILD") != "1" {
		return
	}
	c, err := sessionipc.Client(os.Getenv(sessionipc.Env))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("http://localhost/local/api/agent/whoami")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var caller agentgw.CallerIdentity
	if err := json.NewDecoder(resp.Body).Decode(&caller); err != nil {
		t.Fatal(err)
	}
	json.NewEncoder(os.Stdout).Encode(caller)
}

func TestSessionChannelSDKRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	app, root, manager := newWindowTestApp(t)
	current, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Restore", Agent: "claude-test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, current, "user", "history", "claude-test", "", "", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	program := filepath.Join(dir, "stub")
	stub := `#!/bin/sh
while IFS= read -r line; do
 case "$line" in
 *'"type":"control_request"'*)
 request_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
 printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$request_id";;
 *'"type":"user"'*)
 case "$line $*" in *--caller-token*) echo credential-leak >> "$0.seen";; esac
 if [ -n "$MINDFS_CALLER_TOKEN" ] || [ -z "$MINDFS_SESSION_CHANNEL" ]; then echo missing-channel >> "$0.seen"
 elif [ -n "$MINDFS_INTEGRATION_CLI" ]; then
 "$MINDFS_INTEGRATION_CLI" whoami --json >> "$0.seen" 2>&1
 else
 MINDFS_TEST_SDK_CHILD=1 "$TEST_BINARY" -test.run='^TestSDKChannelCLI$' 2>&1 | sed '/^PASS$/d' >> "$0.seen"
 fi
 printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"sdk-session"}';;
 esac
done
`
	if err := os.WriteFile(program, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_BINARY", os.Args[0])
	for _, messages := range [][]string{{"direct"}, {"/compact", "resume", "switch"}} {
		l, err := sessionipc.Listen()
		if errors.Is(err, syscall.ENOPROTOOPT) || errors.Is(err, syscall.ENOSYS) {
			t.Skip("kernel lacks SO_PEERPIDFD")
		}
		if err != nil {
			t.Fatal(err)
		}
		channels := agentgw.NewSessionChannels(l.Addr().String())
		reg := agentgw.NewCallerRegistry()
		pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude-test", Protocol: agent.ProtocolClaudeSDK, Command: program}}})
		app.Agents = pool
		app.SetRuntimeContext(usecase.RuntimeContextConfig{Channels: channels, Registry: reg, NodeName: "local"}, "u")
		svc := &usecase.Service{Registry: app}
		h := &HTTPHandler{AppContext: app, CallerRegistry: reg}
		srv := NewSessionChannelServer(channels, h.Routes())
		go srv.Serve(l)
		func() {
			defer srv.Close()
			defer pool.CloseAll()
			for _, msg := range messages {
				model := "a"
				if msg == "switch" {
					model = "b"
				}
				if err := svc.SendMessage(ctx, usecase.SendMessageInput{RootID: root, Key: current.Key, Agent: "claude-test", Model: model, Content: msg}); err != nil {
					t.Fatal(err)
				}
				if _, _, ok := reg.TokenForSession(current.Key); ok {
					t.Fatal("legacy token issued")
				}
			}
		}()
	}
	seen, err := os.ReadFile(program + ".seen")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(seen)))
	for i := range 4 {
		var got agentgw.CallerIdentity
		if err := dec.Decode(&got); err != nil || got.SessionKey != current.Key || got.Role != agentgw.RoleChat || got.RootID != root || got.UserID != "u" {
			t.Fatalf("call %d wrong identity, decode=%v, result=%q", i, err, seen)
		}
	}
	if dec.More() {
		t.Fatal("unexpected extra response after restart")
	}
}

// The SDK must launch an app-server per managed chat, even with the same
// configured agent name. Keep both threads open and switch back to the first.
func TestSessionChannelCodex(t *testing.T) {
	testCodexChannel(t, false)
}

// Run with MINDFS_INTEGRATION_CLI pointing to the freshly built binary.
// The local app-server stub exercises the real SDK and bound CLI channel.
func TestSessionWakeCodexCLI(t *testing.T) {
	if os.Getenv("MINDFS_INTEGRATION_CLI") == "" {
		t.Skip("requires built CLI")
	}
	testCodexChannel(t, true)
}

func testCodexChannel(t *testing.T, wake bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	app, root, manager := newWindowTestApp(t)
	program := filepath.Join(t.TempDir(), "codex")
	stub := `#!/bin/sh
while IFS= read -r line; do
 id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
 [ -n "$id" ] || continue
 case "$line" in
 *'"method":"thread/start"'*|*'"method":"thread/resume"'*)
 if [ "$WAKE_TEST" = 1 ]; then
   cwd=$(printf '%s' "$line" | sed -n 's/.*"cwd":"\([^"]*\)".*/\1/p')
   [ -n "$cwd" ] && cd "$cwd" || exit 1
 fi
 printf '{"id":%s,"result":{"thread":{"id":"thread-%s"}}}\n' "$id" "$$";;
 *'"method":"turn/start"'*)
 printf '{"id":%s,"result":{"turn":{"id":"turn-%s"}}}\n' "$id" "$id"
 printf '{"method":"turn/started","params":{"threadId":"thread-%s","turn":{"id":"turn-%s"}}}\n' "$$" "$id"
 if [ "$WAKE_TEST" = 1 ]; then
   if [ ! -e "$0.seen" ]; then
     "$MINDFS_INTEGRATION_CLI" session wake --after 2s read-wake-marker --json > "$0.seen" 2>&1
   else
     case "$line" in *read-wake-marker*) cat wake-marker >> "$0.answer";; *) echo wrong-prompt >> "$0.answer";; esac
   fi
 elif [ -n "$MINDFS_INTEGRATION_CLI" ]; then
 "$MINDFS_INTEGRATION_CLI" whoami --json >> "$0.seen" 2>&1
 else
 MINDFS_TEST_SDK_CHILD=1 "$TEST_BINARY" -test.run='^TestSDKChannelCLI$' 2>&1 | sed '/^PASS$/d' >> "$0.seen"
 fi
 printf '{"method":"turn/completed","params":{"threadId":"thread-%s","turn":{"id":"turn-%s","status":"completed"},"turnId":"turn-%s","usage":{"inputTokens":1,"outputTokens":1}}}\n' "$$" "$id" "$id";;
 *'"method":"thread/unsubscribe"'*) printf '{"id":%s,"result":{"status":"unsubscribed"}}\n' "$id";;
 *) printf '{"id":%s,"result":{}}\n' "$id";;
 esac
done
`
	if err := os.WriteFile(program, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TEST_BINARY": os.Args[0], "MINDFS_INTEGRATION_CLI": os.Getenv("MINDFS_INTEGRATION_CLI"), "LLMUX_API_KEY": ""}
	l, err := sessionipc.Listen()
	if errors.Is(err, syscall.ENOPROTOOPT) || errors.Is(err, syscall.ENOSYS) {
		t.Skip("kernel lacks SO_PEERPIDFD")
	}
	if err != nil {
		t.Fatal(err)
	}
	channels := agentgw.NewSessionChannels(l.Addr().String())
	if wake {
		env["WAKE_TEST"] = "1"
		channels.Receipts, err = agentgw.OpenReceipts(filepath.Join(t.TempDir(), "receipts.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer channels.Receipts.Close()
	}
	reg := agentgw.NewCallerRegistry()
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: program, Env: env}}})
	defer pool.CloseAll()
	app.Agents = pool
	app.SetRuntimeContext(usecase.RuntimeContextConfig{Channels: channels, Registry: reg, NodeName: "local"}, "u")
	svc := &usecase.Service{Registry: app}
	h := &HTTPHandler{AppContext: app, CallerRegistry: reg, NodeName: "local"}
	srv := NewSessionChannelServer(channels, h.Routes())
	go srv.Serve(l)
	defer srv.Close()
	if wake {
		cur, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Wake", Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		key := cur.Key
		app.StartSessionWakes(ctx)
		if err := svc.SendMessage(ctx, usecase.SendMessageInput{RootID: root, Key: key, Agent: "codex", Content: "schedule"}); err != nil {
			t.Fatal(err)
		}
		seen, err := os.ReadFile(program + ".seen")
		if err != nil {
			t.Fatal(err)
		}
		w, err := app.GetSessionWake(ctx, root, key)
		if err != nil || w == nil || w.Status != "waiting" {
			t.Fatalf("reservation: %v %+v, CLI %s", err, w, seen)
		}
		marker := rand.Text()
		if err := os.WriteFile(filepath.Join(manager.Root().RootPath, "wake-marker"), []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		if !pollLCTW(t, 12*time.Second, 50*time.Millisecond, func() bool {
			w, err = app.GetSessionWake(ctx, root, key)
			return err == nil && w != nil && w.Status == "completed"
		}) {
			t.Fatalf("wake did not complete: %+v %v", w, err)
		}
		if got, err := os.ReadFile(program + ".answer"); err != nil || string(got) != marker {
			t.Fatalf("expected a single marker in original working directory, got %q (%v)", got, err)
		}
		return
	}
	keys := []string{}
	for _, name := range []string{"a", "b"} {
		cur, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: name, Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, cur.Key)
	}
	keys = append(keys, keys[0])
	for _, key := range keys {
		if err := svc.SendMessage(ctx, usecase.SendMessageInput{RootID: root, Key: key, Agent: "codex", Content: "identify"}); err != nil {
			t.Fatal(err)
		}
	}
	seen, err := os.ReadFile(program + ".seen")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(seen)))
	for _, key := range keys {
		var got agentgw.CallerIdentity
		if err := dec.Decode(&got); err != nil || got.SessionKey != key || got.Agent != "codex" {
			t.Fatalf("wrong Codex caller %v: %q", err, seen)
		}
	}
}

func TestSessionChannelACP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	app, root, manager := newWindowTestApp(t)
	program := filepath.Join(t.TempDir(), "dsh")
	stub := `#!/bin/sh
while IFS= read -r line;do
 id=$(printf '%s' "$line"|sed -n 's/.*"id": *\([0-9]*\).*/\1/p')
 [ -n "$id" ] || continue
 case "$line" in
 *initialize*) result='{"protocolVersion":1,"agentCapabilities":{}}';;
 *session/new*) result='{"sessionId":"one"}';;
 *session/prompt*)
 case "$line" in *--caller-token*) echo 'leak' >> "$0.seen";;esac
 if [ -n "$MINDFS_INTEGRATION_CLI" ];then
 "$MINDFS_INTEGRATION_CLI" whoami --json >> "$0.seen" 2>&1
 else
 MINDFS_TEST_SDK_CHILD=1 "$TEST_BINARY" -test.run='^TestSDKChannelCLI$' 2>&1|sed '/^PASS$/d' >> "$0.seen"
 fi
 result='{"stopReason":"end_turn"}';;
 *) result='{}';;
 esac
 printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$result"
done
`
	if err := os.WriteFile(program, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	l, err := sessionipc.Listen()
	if errors.Is(err, syscall.ENOPROTOOPT) || errors.Is(err, syscall.ENOSYS) {
		t.Skip("missing kernel process handles")
	}
	if err != nil {
		t.Fatal(err)
	}
	channels := agentgw.NewSessionChannels(l.Addr().String())
	reg := agentgw.NewCallerRegistry()
	env := map[string]string{"TEST_BINARY": os.Args[0], "MINDFS_INTEGRATION_CLI": os.Getenv("MINDFS_INTEGRATION_CLI")}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "dsh", Protocol: agent.ProtocolACP, Command: program, Env: env}}})
	defer pool.CloseAll()
	app.Agents = pool
	app.SetRuntimeContext(usecase.RuntimeContextConfig{Channels: channels, Registry: reg, NodeName: "local"}, "u")
	svc := &usecase.Service{Registry: app}
	h := &HTTPHandler{AppContext: app, CallerRegistry: reg}
	srv := NewSessionChannelServer(channels, h.Routes())
	go srv.Serve(l)
	defer srv.Close()
	cur, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "dsh", Agent: "dsh"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SendMessage(ctx, usecase.SendMessageInput{RootID: root, Key: cur.Key, Agent: "dsh", Content: "identify"}); err != nil {
		t.Fatal(err)
	}
	seen, err := os.ReadFile(program + ".seen")
	if err != nil {
		t.Fatal(err)
	}
	var got agentgw.CallerIdentity
	if err = json.Unmarshal(seen, &got); err != nil || got.SessionKey != cur.Key || got.Agent != "dsh" {
		t.Fatalf("wrong ACP caller %v: %q", err, seen)
	}
}
