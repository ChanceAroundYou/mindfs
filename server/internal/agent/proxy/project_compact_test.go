package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestProjectCompactMessagesScope(t *testing.T) {
	s, err := NewServerWithLiveCompact(foldTestConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	const tool = "mcp__mindfs_router__router_read_log"
	const reader = "mcp__mindfs_router__router_read_archive"
	a := fold.NewTurnArchive(reader)
	a.Record(tool, firstForwardProxyText())
	s.RegisterProjectTurn("turn", upstream.URL, "claude-router-p-1", "claude", a)
	body := bytes.ReplaceAll(firstForwardMessagesBody(t, firstForwardProxyText()), []byte("Bash"), []byte(tool))
	post := func(body []byte) []byte {
		t.Helper()
		if status := proxyPOST(t, s, "/p/turn/v1/messages", body); status != 200 {
			t.Fatal(status)
		}
		return forwarded()
	}
	if !bytes.Equal(post(body), body) {
		t.Fatal("missing read tool must pass through")
	}
	body = append([]byte(`{"tools":[{"name":"`+reader+`"}],`), body[1:]...)
	protected := bytes.Replace(body, []byte("claude-sonnet-4-5"), []byte("claude-sonnet-5-5"), 1)
	if !bytes.Equal(post(protected), protected) || s.ProjectCompactSnapshot("claude", "claude-router-p-1").Status != "guarded" {
		t.Fatal("preserved thinking guard missing")
	}
	compact := post(body)
	if s.ProjectCompactSnapshot("claude", "claude-router-p-1").Status != "ready" {
		t.Fatal("stale guard")
	}
	if len(compact) >= len(body) || !bytes.Contains(compact, []byte("archive_id=")) {
		t.Fatalf("unfolded body: %.240s", compact)
	}
	if !bytes.Equal(post(body), compact) {
		t.Fatal("unstable replay")
	}
	if status, _, _ := proxyRead(t, s, "/p/turn/context/read?archive=111111111111111111111111.txt", nil); status != http.StatusForbidden {
		t.Fatalf("disk read status=%d", status)
	}
	a.Close()
	if !bytes.Equal(post(body), body) {
		t.Fatal("closed binding folded")
	}
}

func TestProjectCompactResponsesLedger(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServerWithLiveCompact(foldTestConfig(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const reader = "router_read_archive"
	a := fold.NewTurnArchive(reader)
	text := firstForwardProxyText()
	a.Record("router_read_log", text)
	s.RegisterProjectTurn("r", "https://example.invalid/v1", "codex-router-p-1", "codex", a)
	body, _ := json.Marshal(map[string]any{"model": "gpt-6.3-astra", "tools": []any{map[string]string{"name": reader}}, "input": []any{
		map[string]string{"type": "function_call", "name": "router_read_log", "call_id": "c1", "arguments": "{}"},
		map[string]string{"type": "function_call_output", "call_id": "c1", "output": text}}})
	for i := 1; i <= 2; i++ {
		sent, stream, finish := s.FoldRouterResponses("r", a, body)
		id := regexp.MustCompile("archive_id=([A-Za-z0-9]+)").FindSubmatch(sent)
		if len(id) != 2 || len(sent) >= len(body) || strings.Contains(string(sent), dir) {
			t.Fatalf("unexpected wire: %.260s", sent)
		}
		if got, ok := a.Read(string(id[1])); !ok || got != text {
			t.Fatal("readback missing")
		}
		stream.Write([]byte("data: " + `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":150,"output_tokens":20,"input_tokens_details":{"cached_tokens":100}}}}` + "\n\n"))
		finish(nil)
		got := s.SessionContextSaving("codex-router-p-1")
		live := s.ProjectCompactSnapshot("codex", "codex-router-p-1")
		if live.Status != "ready" || live.SavedTokens != got.Latest.WireNetSavedTokensEst || live.SavedBytes != len(body)-len(sent) {
			t.Fatalf("workspace diverged from ledger: %+v", live)
		}
		if got.Requests != i || got.Latest.SavedBytes != len(body)-len(sent) || got.Latest.UsageInput != 50 || got.Latest.UsageCacheRead != 100 || got.Latest.FirstForward.ReusedBlocks != i-1 {
			t.Fatalf("ledger: %+v", got)
		}
	}
	b := fold.NewTurnArchive(reader)
	s.UnregisterSession("r")
	s.RegisterProjectTurn("r", "https://example.invalid/v1", "codex-router-p-2", "codex", b)
	if out, _, _ := s.FoldRouterResponses("r", a, body); !bytes.Equal(out, body) {
		t.Fatal("stale opener")
	}
	if out, _, _ := s.FoldRouterResponses("r", b, body); !bytes.Equal(out, body) {
		t.Fatal("unowned original")
	}
	if s.SessionContextSaving("codex-router-p-2").Requests != 0 {
		t.Fatal("session attribution crossed")
	}
}
