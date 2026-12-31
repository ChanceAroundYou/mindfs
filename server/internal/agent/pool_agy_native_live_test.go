package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/types"
)

// Run via testdata/agy-compact.sh with a real AGY but no account or network.
// Only the test adapter injects the local model, after the pool has chosen
// the native path. Model input is the evidence, not the hook's exit status.
func TestAGYNativeCompactLoopback(t *testing.T) {
	cli := os.Getenv("MINDFS_TEST_AGY_CLI")
	if cli == "" {
		t.Skip("requires isolated AGY fixture")
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) != 1 || ifs[0].Name != "lo" {
		t.Fatal("requires loopback-only namespace")
	}
	for _, channel := range []string{"dedicated", ""} {
		name := "shared"
		if channel != "" {
			name = "dedicated"
		}
		t.Run(name, func(t *testing.T) {
			home, work, dir := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			var lines strings.Builder
			for i := 0; i < 300; i++ {
				fmt.Fprintf(&lines, "ok  \texample.com/pkg%d\t0.031s\n", i)
			}
			if err := os.WriteFile(filepath.Join(work, "out"), []byte(lines.String()), 0600); err != nil {
				t.Fatal(err)
			}
			original := "Command exited with code 0.\n\nCommand output:\n" + strings.ReplaceAll(lines.String(), "\n", "\r\n")
			archive := fold.NewArchiveStore(filepath.Join(dir, "antigravity"), 0, 0).PathFor(original)
			quoted := "'" + strings.ReplaceAll(archive, "'", "'\\''") + "'"
			model := &agyCompactModel{}
			srv := httptest.NewServer(model)
			defer srv.Close()
			pool := NewPoolWithOptions(defaultConfig(), PoolOptions{LiveCompactMode: "on", LiveCompactArchiveDir: dir})
			defer pool.CloseAll()
			pool.SetManagedEnv(map[string]string{"MINDFS_CLI": cli})
			pool.openACPSession = func(ctx context.Context, opts acp.OpenOptions) (types.Session, error) {
				if opts.Env["AGY_LLM_GATEWAY_URL"] != "" {
					t.Fatal("native pool changed model routing")
				}
				opts.Command = os.Getenv("AGY")
				opts.Args = append(opts.Args, "--disable-telemetry")
				opts.Env["AGY_LLM_GATEWAY_URL"] = srv.URL
				opts.Env["AGY_LLM_GATEWAY_MODELS"] = "local-test"
				opts.Env["AGY_LLM_GATEWAY_API_KEY"] = "offline-fixture"
				opts.Env["AGY_LLM_GATEWAY_WIRE_PROTOCOL"] = "openai"
				return pool.acp.OpenSession(ctx, opts)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			defer cancel()
			in := types.OpenSessionInput{SessionKey: "offline", RootPath: work, AgentName: "antigravity", SessionChannel: channel}
			setEnabled := func(enabled bool) {
				t.Helper()
				got, err := pool.SetAGYNativeCompactEnabled(enabled)
				if err != nil || !got.Available || got.Enabled != enabled {
					t.Fatalf("change native compact to %t: %+v, %v", enabled, got, err)
				}
			}
			// Launch with the preference off. Re-enabling must work in the
			// process already serving this session, including a probe's process.
			setEnabled(false)
			if channel == "" {
				probe := in
				probe.SessionKey = "probe"
				probe.Probe = true
				if _, err := pool.GetOrCreate(ctx, probe); err != nil {
					t.Fatal(err)
				}
				pool.Close(probe.SessionKey)
			}
			turn := func(prompt string, commands ...string) (string, []string) {
				t.Helper()
				s, err := pool.GetOrCreate(ctx, in)
				if err != nil {
					t.Fatal(err)
				}
				model.mu.Lock()
				model.prompt = "LC_FIXTURE " + prompt
				model.commands = commands
				model.results = nil
				model.mu.Unlock()
				if err := s.SendMessage(ctx, "LC_FIXTURE "+prompt); err != nil {
					t.Fatal(err)
				}
				model.mu.Lock()
				defer model.mu.Unlock()
				if len(model.results) != len(commands)+1 {
					t.Fatalf("%q: got %d model requests", prompt, len(model.results))
				}
				return s.SessionID(), model.results[1:]
			}
			checkChip := func(status string, count, saved int) {
				t.Helper()
				v := pool.AGYNativeCompactSnapshot(in.SessionKey)
				if v == nil || v.Status != status || v.Results != count || v.LatestSavedBytes != saved || v.TotalSavedBytes != saved {
					t.Fatalf("expected %s, %d results and %d bytes, got %+v", status, count, saved, v)
				}
			}
			id, disabled := turn("Check with compaction off", "cat out")
			if disabled[0] != original {
				t.Fatal("disabled hook changed tool output")
			}
			checkChip("off", 0, 0)
			setEnabled(true)
			checkChip("ready", 0, 0)
			active, got := turn("Check the test run", "cat out", "sed -n '50,249p' "+quoted, "cat "+quoted, "cat out; exit 1")
			in.AgentSessionID = active
			if in.AgentSessionID != id {
				t.Fatal("changed session on toggle")
			}
			const middle = "example.com/pkg150"
			if !strings.Contains(got[0], fold.PointerMarker) || !strings.Contains(got[0], archive) || strings.Contains(got[0], middle) || strings.Contains(got[0], "/context/read") {
				t.Fatalf("missing native pointer or wrong archive on first forward (%d model requests)", len(got))
			}
			saved := len(original) - len(got[0])
			checkChip("ready", 1, saved)
			pool.Close(in.SessionKey)
			raw, err := os.ReadFile(archive)
			if err != nil || string(raw) != original {
				t.Fatalf("archive mismatch: %v (%d bytes)", err, len(raw))
			}
			for i, output := range got[1:] {
				if !strings.Contains(output, middle) || strings.Contains(output, fold.PointerMarker) ||
					(i == 0 && strings.Contains(output, "example.com/pkg0")) ||
					(i == 1 && !strings.Contains(output, "example.com/pkg299")) ||
					(i == 2 && !strings.Contains(output, "code 1")) {
					t.Fatalf("readback or failure folded at %d", i+1)
				}
			}
			resumed, line := turn("Check the archived line", "sed -n '154p' "+quoted)
			if resumed != in.AgentSessionID || !strings.Contains(line[0], middle) || strings.Contains(line[0], "pkg149") {
				t.Fatal("missing requested archive line after resume")
			}
			checkChip("ready", 1, saved)
			_, full := turn("Show the full output verbatim", "cat out")
			checkChip("ready", 1, saved)
			setEnabled(false)
			checkChip("off", 1, saved)
			control := full[0]
			if control != original || len(control)-len(got[0]) < 1024 {
				t.Fatalf("verbatim control invalid (%d bytes)", len(control))
			}
			if rows := pool.compactProxy.SessionFoldUsage(in.SessionKey); len(rows) != 0 {
				t.Fatal("hook fabricated model usage")
			}
			t.Logf("archive=%d B, model tool output: verbatim=%d B, compact=%d B", len(raw), len(control), len(got[0]))
		})
	}
}

type agyCompactModel struct {
	mu                sync.Mutex
	prompt            string
	sequence          int
	commands, results []string
}

func (m *agyCompactModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		fmt.Fprint(w, `{"object":"list","data":[{"id":"local-test","object":"model","owned_by":"mock","created":12}]}`)
		return
	}
	var body struct {
		Tools    []json.RawMessage
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
		Stream bool
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, "bad input", 400)
		return
	}
	msg := map[string]any{"role": "assistant", "content": "DONE"}
	finish := "stop"
	// AGY can issue extra background requests, including after the final
	// turn. Only consume the scripted steps for this conversation.
	var marker string

	var last string
	for _, row := range body.Messages {
		if row.Role == "user" && strings.Contains(string(row.Content), "LC_FIXTURE") {

			marker = string(row.Content)
		}
		if row.Role == "tool" {
			var content string
			var result struct{ Output string }
			if json.Unmarshal(row.Content, &content) == nil && json.Unmarshal([]byte(content), &result) == nil {
				last = result.Output
			}
		}
	}
	if len(body.Tools) > 0 {
		// A resumed AGY can replay the previous prompt while summarizing.
		// Only the current turn may consume commands. The final request answers it.
		m.mu.Lock()
		var command string
		n := len(m.results)
		if m.prompt != "" && strings.Contains(marker, m.prompt) && n <= len(m.commands) {
			m.results = append(m.results, last)
			if n < len(m.commands) {
				command = m.commands[n]
				m.sequence++
			}
		}
		seq := m.sequence
		m.mu.Unlock()
		if command != "" {
			args, _ := json.Marshal(map[string]any{"CommandLine": command, "WaitMsBeforeAsync": 4000, "toolSummary": "fixture"})
			delete(msg, "content")
			msg["tool_calls"] = []any{map[string]any{"index": 0, "id": fmt.Sprintf("call_%d", seq), "type": "function", "function": map[string]string{"name": "run_command", "arguments": string(args)}}}
			finish = "tool_calls"
		}
	}
	data, _ := json.Marshal(msg)
	if body.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", data)
		fmt.Fprintf(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", finish)
	} else {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":%s,"finish_reason":%q}]}`, data, finish)
	}
}
