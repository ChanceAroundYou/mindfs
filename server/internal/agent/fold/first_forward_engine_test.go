package fold

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func firstForwardLogText(t *testing.T, lines int) string {
	t.Helper()
	var builder strings.Builder
	for i := 0; i < lines; i++ {
		builder.WriteString("[2026-12-23T10:00:00Z] worker started id=0xdeadbeefcafebabe\n")
	}
	return strings.TrimSuffix(builder.String(), "\n")
}

func firstForwardBody(t *testing.T, items ...string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"items": items})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func firstForwardTestConfig() Config {
	cfg := engineTestConfig()
	cfg.FirstForwardMinBytes = 4096
	cfg.FirstForwardMinSavings = 1024
	return cfg
}

func newFirstForwardEngine(t *testing.T, cfg Config, adapter Adapter, dir string) *Engine {
	t.Helper()
	return NewEngine(cfg, adapter, NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
}

func TestFirstForwardArchivesThenReusesAcrossRequestsAndRestart(t *testing.T) {
	dir := t.TempDir()
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"tail app.log"}`}
	engine := newFirstForwardEngine(t, firstForwardTestConfig(), adapter, dir)
	text := firstForwardLogText(t, 200)
	body := firstForwardBody(t, text)
	session := newTestSession()
	log := NewFirstForwardLog(dir, "session-reuse")
	session.FirstForward = NewFirstForwardState(log)

	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Unix(100, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Folded || out.Verdict.Reason != GateFirstForward {
		t.Fatalf("first request verdict=%+v folded=%v", out.Verdict, out.Folded)
	}
	ff := out.FirstForward
	if ff == nil || ff.Blocks != 1 || ff.NewBlocks != 1 || ff.ReusedBlocks != 0 || ff.ArchiveOK != 1 {
		t.Fatalf("first ledger = %+v", ff)
	}
	if ff.OriginalBytes != len(text) || ff.CompactedBytes <= 0 || ff.FirstForwardBytes <= 0 {
		t.Fatalf("first byte accounting = %+v", ff)
	}
	if ff.Categories[FirstForwardRepeatedLog] != 1 {
		t.Fatalf("categories = %+v", ff.Categories)
	}
	firstBody := out.Body
	if !strings.Contains(string(firstBody), PointerMarker) || strings.Contains(string(firstBody), text) {
		t.Fatalf("first forwarded body did not replace the original result")
	}
	archive := filepath.Join(dir, archiveName(text))
	stored, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) != text {
		t.Fatalf("archive content mismatch: got %d bytes want %d", len(stored), len(text))
	}
	if ff.OriginalBytes-ff.FirstForwardBytes < 1024 {
		t.Fatalf("expected meaningful savings, ledger=%+v", ff)
	}

	// A repeat of the same request reuses the first representation without
	// writing the archive again or emitting a second pointer form.
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	out2, err := engine.Fold(Request{Body: body, Session: session, Now: time.Unix(101, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(archive); err != nil {
		t.Fatalf("reuse should restore a missing owned archive, stat err=%v", err)
	}
	if !out2.Folded || out2.FirstForward.ReusedBlocks != 1 || out2.FirstForward.NewBlocks != 0 {
		t.Fatalf("second ledger = %+v", out2.FirstForward)
	}
	if string(out2.Body) != string(firstBody) {
		t.Fatalf("reuse changed the compacted representation")
	}

	// Restart: a fresh process rebuilds the state from the JSONL log and still
	// reuses the same literal and archive.
	restarted := newTestSession()
	restarted.FirstForward = NewFirstForwardState(NewFirstForwardLog(dir, "session-reuse"))
	out3, err := engine.Fold(Request{Body: body, Session: restarted, Now: time.Unix(102, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out3.Folded || out3.FirstForward.ReusedBlocks != 1 || out3.FirstForward.NewBlocks != 0 {
		t.Fatalf("restored ledger = %+v", out3.FirstForward)
	}
	if string(out3.Body) != string(firstBody) {
		t.Fatalf("restored literal differs from the first representation")
	}
}

func TestFirstForwardArchiveFailureKeepsEachBlockAndReportsFallback(t *testing.T) {
	dir := t.TempDir()
	failedText := firstForwardLogText(t, 150)
	okText := strings.Repeat("[2026-12-23T10:00:01Z] listener ready port=8080\n", 120)
	okText = strings.TrimSuffix(okText, "\n")
	// Pre-create the first block's archive name as a directory so only that
	// block's write fails; the second block must still compact normally.
	if err := os.Mkdir(filepath.Join(dir, archiveName(failedText)), 0o700); err != nil {
		t.Fatal(err)
	}
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"tail app.log"}`, singleRound: true}
	engine := newFirstForwardEngine(t, firstForwardTestConfig(), adapter, dir)
	session := newTestSession()
	body := firstForwardBody(t, failedText, okText)
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Unix(200, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	ff := out.FirstForward
	if ff == nil || ff.ArchiveAttempts != 2 || ff.ArchiveOK != 1 || ff.ArchiveFailures != 1 {
		t.Fatalf("archive accounting = %+v", ff)
	}
	if ff.Blocks != 1 || ff.KeptBlocks != 1 || ff.FallbackReasons[FirstForwardFallbackArchive] != 1 {
		t.Fatalf("fallback accounting = %+v", ff)
	}
	var items struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(out.Body, &items); err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 2 || items.Items[0] != failedText {
		t.Fatalf("failed block must remain verbatim")
	}
	if strings.Contains(items.Items[1], okText) || !strings.Contains(items.Items[1], archiveName(okText)) {
		t.Fatalf("successful block should be replaced by its archive pointer")
	}
	if _, err := os.Stat(filepath.Join(dir, archiveName(okText))); err != nil {
		t.Fatalf("successful archive missing: %v", err)
	}
}

func TestFirstForwardPreviewDoesNotWriteArchiveLogOrState(t *testing.T) {
	dir := t.TempDir()
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"tail app.log"}`}
	engine := newFirstForwardEngine(t, firstForwardTestConfig(), adapter, dir)
	text := firstForwardLogText(t, 200)
	body := firstForwardBody(t, text)
	session := newTestSession()
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Unix(300, 0), FoldAllowed: true, Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.FirstForward == nil || !out.FirstForward.Preview || out.FirstForward.Blocks == 0 {
		t.Fatalf("preview ledger = %+v", out.FirstForward)
	}
	if session.FirstForward != nil {
		t.Fatalf("preview must not attach first-forward state")
	}
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Fatalf("preview wrote archive/log files: %v", entries)
	}
}

func TestFirstForwardPreservedSourceIsNotHistoricallyFolded(t *testing.T) {
	dir := t.TempDir()
	adapter := &fakeAdapter{
		toolName: "Read", inputSummary: `{"file_path":"/repo/service.go"}`,
		lastUserText: "please review this file",
	}
	engine := newFirstForwardEngine(t, firstForwardTestConfig(), adapter, dir)
	source := strings.Repeat("func exportedHandler(input string) error {\n\treturn nil\n}\n", 80)
	body := firstForwardBody(t, source)
	session := newTestSession()
	for i := 0; i < 2; i++ {
		out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Unix(int64(400+i), 0), FoldAllowed: true})
		if err != nil {
			t.Fatal(err)
		}
		if out.Folded || out.FirstForward.Blocks != 0 || out.FirstForward.FallbackReasons[FirstForwardPreserveSource] != 1 {
			t.Fatalf("request %d folded preserved source: verdict=%+v ff=%+v", i, out.Verdict, out.FirstForward)
		}
		if string(out.Body) != string(body) {
			t.Fatalf("request %d modified preserved source", i)
		}
	}
}

func TestFirstForwardUserFullRequestPreservesText(t *testing.T) {
	dir := t.TempDir()
	adapter := &fakeAdapter{
		toolName: "Bash", inputSummary: `{"command":"tail app.log"}`,
		lastUserText: "请保留完整输出，不要精简，原文给我。",
	}
	engine := newFirstForwardEngine(t, firstForwardTestConfig(), adapter, dir)
	text := firstForwardLogText(t, 200)
	body := firstForwardBody(t, text)
	out, err := engine.Fold(Request{Body: body, Session: newTestSession(), Now: time.Unix(500, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Folded || out.FirstForward.Blocks != 0 || out.FirstForward.FallbackReasons[FirstForwardPreserveUser] != 1 {
		t.Fatalf("user full request was folded: %+v %+v", out.Verdict, out.FirstForward)
	}
	if string(out.Body) != string(body) {
		t.Fatalf("user full request changed body")
	}
}

func TestFirstForwardNotSmallerLeavesOriginal(t *testing.T) {
	dir := t.TempDir()
	cfg := firstForwardTestConfig()
	cfg.FirstForwardMinSavings = 1 << 30
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"tail app.log"}`}
	engine := newFirstForwardEngine(t, cfg, adapter, dir)
	text := firstForwardLogText(t, 100)
	body := firstForwardBody(t, text)
	out, err := engine.Fold(Request{Body: body, Session: newTestSession(), Now: time.Unix(600, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Folded || out.FirstForward.Blocks != 0 || out.FirstForward.FallbackReasons[FirstForwardFallbackNotSmaller] != 1 {
		t.Fatalf("not-smaller accounting = %+v verdict=%+v", out.FirstForward, out.Verdict)
	}
	if string(out.Body) != string(body) {
		t.Fatalf("not-smaller request changed body")
	}
}

func TestFirstForwardCanBeTurnedOff(t *testing.T) {
	off := false
	cfg := firstForwardTestConfig()
	cfg.FirstForward = &off
	cfg.KeepRounds = 1
	dir := t.TempDir()
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"tail app.log"}`}
	engine := newFirstForwardEngine(t, cfg, adapter, dir)
	text := firstForwardLogText(t, 200)
	body := firstForwardBody(t, text)
	out, err := engine.Fold(Request{Body: body, Session: newTestSession(), Now: time.Unix(700, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Folded || out.FirstForward != nil || string(out.Body) != string(body) {
		t.Fatalf("disabled first-forward still acted: folded=%v ff=%+v", out.Folded, out.FirstForward)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("disabled first-forward wrote files: %v %v", entries, err)
	}
}

func TestFirstForwardAlreadyCompactedBodyIsNotFoldedAgain(t *testing.T) {
	dir := t.TempDir()
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"tail app.log"}`}
	engine := newFirstForwardEngine(t, firstForwardTestConfig(), adapter, dir)
	text := firstForwardLogText(t, 200)
	session := newTestSession()
	first, err := engine.Fold(Request{Body: firstForwardBody(t, text), Session: session, Now: time.Unix(800, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := engine.Fold(Request{Body: first.Body, Session: session, Now: time.Unix(801, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if second.Folded || string(second.Body) != string(first.Body) {
		t.Fatalf("already compacted body was folded again: %+v", second.Verdict)
	}
	if second.FirstForward.Blocks != 0 || second.FirstForward.ArchiveAttempts != 0 {
		t.Fatalf("second pass ledger = %+v", second.FirstForward)
	}
}
