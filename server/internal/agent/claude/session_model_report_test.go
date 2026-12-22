package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTranscript(t *testing.T, configDir, root, sessionID string, lines ...string) {
	t.Helper()
	dir := filepath.Join(configDir, "projects", claudeProjectDirName(root))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir transcript dir: %v", err)
	}
	body := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, sessionID+".jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
}

func TestModelReportReadsTranscriptSelfReport(t *testing.T) {
	configDir := t.TempDir()
	root := t.TempDir()
	sid := "sess-report"
	writeTranscript(t, configDir, root, sid,
		`{"type":"user","message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","isSidechain":false,"message":{"model":"claude-sonnet-4-5","role":"assistant"}}`,
		`{"type":"assistant","isSidechain":true,"message":{"model":"claude-haiku-4-5","role":"assistant"}}`,
		`{"type":"assistant","isSidechain":false,"message":{"model":"deepseek/deepseek-v4.1-flash-1017","role":"assistant"}}`,
		`{"type":"result","subtype":"success"}`,
	)
	s := &session{
		sessionID:   sid,
		rootPath:    root,
		baseEnv:     map[string]string{"CLAUDE_CONFIG_DIR": configDir},
		initModel:   "sonnet",
		resultModel: "sonnet",
	}
	report := s.ModelReport()
	if report.SelectedModel != "sonnet" || report.SelectedModelSource != "claude.stream_json.system.init.model" {
		t.Fatalf("selected = %q/%q", report.SelectedModel, report.SelectedModelSource)
	}
	if report.ReportedModel != "deepseek/deepseek-v4.1-flash-1017" ||
		report.ReportedModelSource != "claude.stream_json.assistant.message.model" {
		t.Fatalf("reported = %q/%q", report.ReportedModel, report.ReportedModelSource)
	}
}

func TestModelReportFallsBackToResultModelUsage(t *testing.T) {
	s := &session{
		sessionID:   "no-transcript",
		rootPath:    t.TempDir(),
		baseEnv:     map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir()},
		initModel:   "claude-sonnet-5",
		resultModel: "claude-sonnet-5",
	}
	report := s.ModelReport()
	if report.ReportedModel != "claude-sonnet-5" ||
		report.ReportedModelSource != "claude.stream_json.result.modelUsage" {
		t.Fatalf("reported = %q/%q", report.ReportedModel, report.ReportedModelSource)
	}
}

func TestModelReportIgnoresSidechainOnlyTranscript(t *testing.T) {
	configDir := t.TempDir()
	root := t.TempDir()
	sid := "sidechain-only"
	writeTranscript(t, configDir, root, sid,
		`{"type":"assistant","isSidechain":true,"message":{"model":"claude-haiku-4-5"}}`,
	)
	s := &session{
		sessionID:   sid,
		rootPath:    root,
		baseEnv:     map[string]string{"CLAUDE_CONFIG_DIR": configDir},
		initModel:   "sonnet",
		resultModel: "sonnet",
	}
	report := s.ModelReport()
	if report.ReportedModel != "sonnet" ||
		report.ReportedModelSource != "claude.stream_json.result.modelUsage" {
		t.Fatalf("reported = %q/%q", report.ReportedModel, report.ReportedModelSource)
	}
}
