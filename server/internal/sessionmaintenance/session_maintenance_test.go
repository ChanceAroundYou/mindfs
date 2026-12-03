package sessionmaintenance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanImagesPreservesRecordsAndUUIDChain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	raw := `{"type":"user","uuid":"u1","message":{"role":"user","content":"hello"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"image","source":{"type":"base64","data":"AAAAAAAA"}}]}}
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := CleanImages(path)
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedImages != 1 || result.ReclaimedBytes <= 0 {
		t.Fatalf("unexpected clean result: %+v", result)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(after)), "\n")
	if len(lines) != 2 {
		t.Fatalf("record count changed: %d", len(lines))
	}
	if !strings.Contains(lines[0], `"uuid":"u1"`) || !strings.Contains(lines[1], `"parentUuid":"u1"`) {
		t.Fatalf("uuid chain changed: %s", string(after))
	}
	if strings.Contains(string(after), `"data":"AAAA`) || !strings.Contains(string(after), "[image removed:") {
		t.Fatalf("image block not replaced safely: %s", string(after))
	}
	if _, err := os.Stat(result.BackupPath); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}

func TestCleanLocksRemovesOnlyDeadPIDs(t *testing.T) {
	dir := t.TempDir()
	dead := filepath.Join(dir, "99999999.json")
	alive := filepath.Join(dir, "1.json")
	if err := os.WriteFile(dead, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alive, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := CleanLocks(dir)
	if len(result.Removed) != 1 || result.Removed[0] != dead {
		t.Fatalf("unexpected removed locks: %#v", result.Removed)
	}
	if _, err := os.Stat(alive); err != nil {
		t.Fatalf("live PID lock was removed: %v", err)
	}
}

func TestPurgeEmptyRefusesConversationWithText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	raw := `{"type":"user","message":{"role":"user","content":"hello"}}` + "\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := PurgeEmpty(path)
	if err != nil {
		t.Fatal(err)
	}
	if result.Purged {
		t.Fatal("conversation with text must not be purged")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("transcript disappeared: %v", err)
	}
}

func TestCleanImagesHonorsKeepBackupsFalse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	raw := `{"type":"user","uuid":"u1","message":{"role":"user","content":"hello"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"image","source":{"type":"base64","data":"AAAAAAAA"}}]}}
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	no := false
	result, err := CleanImagesWithOptions(path, Options{KeepBackups: &no})
	if err != nil {
		t.Fatal(err)
	}
	if result.BackupPath != "" {
		t.Fatalf("keep_backups=false must not leave a backup, got %q", result.BackupPath)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup file: %v", err)
	}
}

func TestPurgeEmptyKeepsToolOnlyAndCodexContent(t *testing.T) {
	dir := t.TempDir()
	toolOnly := filepath.Join(dir, "tool-only.jsonl")
	raw := `{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":"ok"}]}}` + "\n"
	if err := os.WriteFile(toolOnly, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := PurgeEmpty(toolOnly)
	if err != nil {
		t.Fatal(err)
	}
	if result.Purged {
		t.Fatal("a tool-only turn is not an empty transcript")
	}

	codex := filepath.Join(dir, "codex.jsonl")
	rollout := `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"real answer"}]}}` + "\n"
	if err := os.WriteFile(codex, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err = PurgeEmpty(codex)
	if err != nil {
		t.Fatal(err)
	}
	if result.Purged {
		t.Fatal("Codex rollout content must never be read as empty")
	}
}

func TestCleanImagesNeverOverwritesAnEarlierBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	first := `{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"image","source":{"type":"base64","data":"FIRST"}}]}}` + "\n"
	second := `{"type":"assistant","uuid":"a2","message":{"role":"assistant","content":[{"type":"image","source":{"type":"base64","data":"SECOND"}}]}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	firstResult, err := CleanImages(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	secondResult, err := CleanImages(path)
	if err != nil {
		t.Fatal(err)
	}
	if secondResult.BackupPath == firstResult.BackupPath || secondResult.BackupPath == "" {
		t.Fatalf("second backup = %q, first = %q; must not overwrite", secondResult.BackupPath, firstResult.BackupPath)
	}
	original, err := os.ReadFile(firstResult.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != first {
		t.Fatalf("first backup was overwritten: %q", original)
	}
	latest, err := os.ReadFile(secondResult.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(latest) != second {
		t.Fatalf("second backup does not hold the second original: %q", latest)
	}
}

func TestPurgeCapabilityIsHarnessSpecific(t *testing.T) {
	if !ForHarness("claude").SupportsPurge() {
		t.Fatal("Claude native transcripts must support explicit purge")
	}
	if ForHarness("codex").SupportsPurge() {
		t.Fatal("Codex rollout must not be purged by the Claude empty-shape heuristic")
	}
}

func TestCleanImagesRewritesEveryJSONLRecordWithoutDroppingIt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	raw := `{"type":"user","uuid":"u1","message":{"role":"user","content":"hello"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"image","source":{"type":"base64","data":"AAAAAAAA"}}]}}
{"type":"assistant","uuid":"a2","parentUuid":"a1","message":{"role":"assistant","content":[{"type":"image","source":{"type":"base64","data":"BBBBBBBB"}}]}}
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := CleanImages(path)
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedImages != 2 {
		t.Fatalf("RemovedImages=%d, want 2", result.RemovedImages)
	}
	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleaned), `"type":"image"`) {
		t.Fatalf("image block survived: %s", cleaned)
	}
	if !strings.Contains(string(cleaned), `"uuid":"a2"`) || !strings.Contains(string(cleaned), `"parentUuid":"a1"`) {
		t.Fatalf("uuid chain was not preserved: %s", cleaned)
	}
	if lines := strings.Count(strings.TrimSpace(string(cleaned)), "\n") + 1; lines != 3 {
		t.Fatalf("record count changed: %d", lines)
	}
}

func TestInspectTranscriptCountsLinesAndImageBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	plainImageWord := `{"text":"image"}`
	imageLine := `{"type": "input_image","data":"AAAA"}`
	last := `{"type":"assistant"}`
	raw := plainImageWord + "\n" + imageLine + "\n" + last
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	stats := inspectTranscript(path)
	if stats.bytes != int64(len(raw)) || stats.lines != 3 {
		t.Fatalf("size=%d lines=%d, want %d and 3", stats.bytes, stats.lines, len(raw))
	}
	if stats.imageBlocks != 1 || stats.imageBytes != int64(len("AAAA")) {
		t.Fatalf("images=%d/%d, want 1 block and 4 bytes (only the input_image record)", stats.imageBlocks, stats.imageBytes)
	}
}

func TestWindowsPidAliveChecksProcessState(t *testing.T) {
	source, err := os.ReadFile("pid_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, token := range []string{"OpenProcess", "GetExitCodeProcess", "stillActive"} {
		if !strings.Contains(text, token) {
			t.Fatalf("Windows pidAlive lost %q; stale locks would never be cleaned there", token)
		}
	}
}

func TestRescuePreviewCountsWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	raw := strings.Join([]string{
		`{"type":"user","uuid":"u1","message":{"content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"base64","data":"` + strings.Repeat("A", 512) + `"}}]}]}}`,
		`{"type":"attachment","uuid":"a1","timestamp":"t","attachment":{"type":"instructions","files":[{"path":"/tmp/AGENTS.md","content":"` + strings.Repeat("x", 256) + `"}]}}`,
	}, "\n")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	preview, err := PreviewRescue(path, Options{AttachmentThreshold: 32})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Images != 1 {
		t.Fatalf("expected 1 image, got %d", preview.Images)
	}
	if preview.ImageBytes != 512 {
		t.Fatalf("expected 512 image bytes, got %d", preview.ImageBytes)
	}
	if preview.Attachments != 1 {
		t.Fatalf("expected 1 attachment string, got %d", preview.Attachments)
	}
	if preview.AttachmentBytes <= 0 {
		t.Fatalf("expected positive attachment bytes, got %d", preview.AttachmentBytes)
	}
	if preview.ReclaimedBytes <= 0 {
		t.Fatalf("expected positive reclaim estimate, got %d", preview.ReclaimedBytes)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != raw {
		t.Fatal("preview must not modify the transcript")
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatal("preview must not create a backup")
	}
}

func TestRescueTranscriptReplacesBlocksKeepsStructureAndRestores(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	longText := strings.Repeat("x", 256)
	raw := strings.Join([]string{
		`{"type":"user","uuid":"u1","parentUuid":null,"message":{"content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"base64","data":"` + strings.Repeat("A", 512) + `"}}]}]}}`,
		`{"type":"attachment","uuid":"a1","parentUuid":"u1","timestamp":"t","attachment":{"type":"instructions","files":[{"path":"/tmp/AGENTS.md","content":"` + longText + `"}]}}`,
	}, "\n")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := RescueTranscript(path, Options{AttachmentThreshold: 32})
	if err != nil {
		t.Fatal(err)
	}
	if result.Images != 1 || result.Attachments != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.BackupPath == "" {
		t.Fatal("rescue must leave a backup by default")
	}
	if result.ReclaimedBytes <= 0 {
		t.Fatalf("expected positive reclaimed bytes, got %d", result.ReclaimedBytes)
	}
	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(cleaned)
	if strings.Contains(text, `"type":"image"`) || strings.Contains(text, strings.Repeat("A", 512)) {
		t.Fatal("image block survived rescue")
	}
	if !strings.Contains(text, "[image removed:") {
		t.Fatal("image placeholder missing")
	}
	if strings.Contains(text, longText) {
		t.Fatal("long attachment text survived rescue")
	}
	if !strings.Contains(text, `"/tmp/AGENTS.md"`) {
		t.Fatal("short attachment metadata must be preserved")
	}
	if got := len(strings.Split(text, "\n")); got != 2 {
		t.Fatalf("record count changed: %d", got)
	}
	if !strings.Contains(text, `"parentUuid":"u1"`) {
		t.Fatal("uuid chain must be preserved")
	}

	backup, err := os.ReadFile(result.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(backup) != raw {
		t.Fatal("backup must hold the original bytes")
	}

	restored, err := RestoreLatestBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	if restored.BackupPath != result.BackupPath {
		t.Fatalf("restored wrong backup: %s", restored.BackupPath)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != raw {
		t.Fatal("restore did not bring the original transcript back")
	}
}

func TestRescueCodexInputImageBecomesInputText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	raw := `{"type":"response_item","payload":{"type":"custom_tool_call_output","output":[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"data:image/jpeg;base64,AAAA","detail":"high"}]}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	stats := inspectTranscript(path)
	if stats.imageBlocks != 1 {
		t.Fatalf("expected 1 codex image block, got %d", stats.imageBlocks)
	}
	if stats.imageBytes != int64(len("data:image/jpeg;base64,AAAA")) {
		t.Fatalf("unexpected image bytes: %d", stats.imageBytes)
	}
	if _, err := RescueTranscript(path, Options{}); err != nil {
		t.Fatal(err)
	}
	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(cleaned)
	if strings.Contains(text, `"input_image"`) || strings.Contains(text, "image_url") {
		t.Fatal("codex image block survived rescue")
	}
	if !strings.Contains(text, `"type":"input_text"`) || !strings.Contains(text, "[image removed:") {
		t.Fatal("codex placeholder must be input_text so the importer accepts it")
	}
}

func TestDiagnoseCarriesIdentityAndRescueTotals(t *testing.T) {
	projects := t.TempDir()
	dir := filepath.Join(projects, "-tmp-project")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sid.jsonl")
	raw := `{"type":"attachment","uuid":"a1","attachment":{"type":"instructions","files":[{"path":"/tmp/AGENTS.md","content":"` + strings.Repeat("x", 8192) + `"}]}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Diagnose([]Entry{{
		SessionKey: "sid", Agent: "claude", AgentSessionID: "sid",
		RootID: "r1", ProjectName: "Project", SessionName: "Named session",
	}}, Options{ClaudeProjectsDir: projects})
	if len(report.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(report.Sessions))
	}
	item := report.Sessions[0]
	if item.RootID != "r1" || item.ProjectName != "Project" || item.SessionName != "Named session" {
		t.Fatalf("identity not propagated: %+v", item)
	}
	if item.AttachmentBytes <= 0 || item.AttachmentItems == 0 {
		t.Fatalf("attachment totals not detected: %+v", item)
	}
}
