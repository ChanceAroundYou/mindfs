package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/types"
)

// A real ephemeral Codex process with only local, deterministic upstream events.
func TestProjectCompactCodexAppServer(t *testing.T) {
	path, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex unavailable")
	}
	p := NewPoolWithOptions(Config{}, PoolOptions{LiveCompactMode: "on", LiveCompactArchiveDir: t.TempDir()})
	defer p.CloseAll()
	if !p.ProjectCompactEnabled("codex") {
		t.Fatal("compact disabled")
	}
	a := fold.NewTurnArchive("router_read_archive")
	defer a.Close()
	text := strings.Repeat("[2026-12-23T10:00:00Z] worker started id=0xdeadbeefcafebabe\n", 155)
	var requests, reads atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Tools []struct{ Name string }
			Input []struct {
				Type   string
				Output json.RawMessage
			}
		}
		if json.Unmarshal(raw, &req) != nil || len(req.Tools) != 2 || strings.Contains(string(raw), "additional_tools") {
			t.Error("unfiltered request")
			w.WriteHeader(400)
			return
		}
		item := `{"type":"function_call","name":"router_read_log","id":"fc_1","arguments":"{}","call_id":"call_a"}`
		switch requests.Add(1) {
		case 1:
		case 2:
			match := regexp.MustCompile("archive_id=([A-Za-z0-9]+)").FindSubmatch(raw)
			if len(match) != 2 || len(raw) >= len(text)+3000 {
				t.Errorf("request not reduced: bytes=%d output=%.110s", len(raw), req.Input[len(req.Input)-1].Output)
				w.WriteHeader(400)
				return
			}
			item = fmt.Sprintf(`{"type":"function_call","name":"router_read_archive","id":"fc_2","arguments":"{\"archive_id\":\"%s\"}","call_id":"call_b"}`, match[1])
		case 3:
			if !strings.Contains(string(raw), "original verified") {
				t.Error("readback not returned")
			}
			item = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"done"}]}`
		default:
			t.Error("unexpected retry")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", `{"type":"response.created","response":{"id":"r1"}}`, `{"type":"response.output_item.done","item":`+item+`}`, `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+item+`],"usage":{"input_tokens":200,"output_tokens":10,"total_tokens":210}}}`)
	}))
	defer mock.Close()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(fmt.Sprintf("model_provider='llmux'\n[model_providers.llmux]\nname='fixture'\nwire_api='responses'\nenv_key='LLMUX_API_KEY'\nbase_url='%s/v1'\n", mock.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	in := codexRouterInput()
	in.ConfigDir = home
	in.SessionKey = "codex-router-p-123"
	in.ToolPolicy.ProjectArchive = a
	in.ToolPolicy.AllowedTools = []string{types.RouterToolPrefix + "router_read_log", types.RouterToolPrefix + "router_read_archive"}
	in.Tools[0].Name = "router_read_log"
	in.Tools[0].Handler = func(context.Context, json.RawMessage) (string, error) {
		a.Record("router_read_log", text)
		return text, nil
	}
	in.Tools = append(in.Tools, types.ToolSpec{Name: "router_read_archive", Description: "Read back", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"archive_id": map[string]any{"type": "string"}}}, Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
		var q map[string]string
		if err := json.Unmarshal(args, &q); err != nil {
			return "", err
		}
		if got, ok := a.Read(q["archive_id"]); !ok || got != text {
			t.Error("lost original")
		}
		reads.Add(1)
		return "original verified", nil
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	sess, err := p.openSession(ctx, ProtocolCodexSDK, Definition{Command: path, Env: map[string]string{"LLMUX_API_KEY": "fixture"}}, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	ctx, metrics := types.WithProjectMetrics(ctx, time.Now())
	if err := sess.SendMessage(ctx, "inspect log"); err != nil {
		t.Fatal(err)
	}
	if metrics.Requests() != int64(requests.Load()) || metrics.FirstEvent() <= 0 {
		t.Fatalf("main metrics %d/%d, first %s", metrics.Requests(), requests.Load(), metrics.FirstEvent())
	}
	summary := p.SessionContextSaving(in.SessionKey)
	if requests.Load() != 3 || reads.Load() != 1 || summary.Requests != 2 || summary.Latest.SavedBytes < 4096 || summary.Latest.UsageInput != 200 {
		t.Fatalf("requests=%d reads=%d ledger=%+v", requests.Load(), reads.Load(), summary)
	}
	t.Logf("latest forwarded %d -> %d bytes", summary.Latest.ReqBytes, summary.Latest.FoldedBytes)
}
