package codex

import (
	"os"
	"path/filepath"
	"testing"
)

func writeRollout(t *testing.T, home, threadID, firstLine string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "10")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir rollout dir: %v", err)
	}
	path := filepath.Join(dir, "rollout-2026-12-10T10-00-00-"+threadID+".jsonl")
	if err := os.WriteFile(path, []byte(firstLine+"\n"), 0o644); err != nil {
		t.Fatalf("write rollout: %v", err)
	}
}

func TestModelReportReadsRolloutProvenance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	threadID := "thread-report"
	writeRollout(t, home, threadID,
		`{"type":"session_meta","payload":{"model":"gpt-6.2-sol","base_instructions":{"provenance":{"model":"gpt-6.2-sol-prov"}}}}`)

	s := &session{threadID: threadID}
	report := s.ModelReport()
	if report.SelectedModel != "gpt-6.2-sol-prov" ||
		report.SelectedModelSource != "codex.rollout.session_meta.base_instructions.provenance.model" {
		t.Fatalf("selected = %q/%q", report.SelectedModel, report.SelectedModelSource)
	}
	if report.ReportedModel != "gpt-6.2-sol-prov" ||
		report.ReportedModelSource != "codex.rollout.session_meta.base_instructions.provenance.model" {
		t.Fatalf("reported = %q/%q", report.ReportedModel, report.ReportedModelSource)
	}
}

func TestModelReportFallsBackToRolloutPayloadModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	threadID := "thread-legacy"
	writeRollout(t, home, threadID, `{"type":"session_meta","payload":{"model":"gpt-6.1"}}`)

	s := &session{threadID: threadID}
	report := s.ModelReport()
	if report.SelectedModel != "gpt-6.1" || report.SelectedModelSource != "codex.rollout.session_meta.model" {
		t.Fatalf("selected = %q/%q", report.SelectedModel, report.SelectedModelSource)
	}
}

func TestModelReportWithoutRolloutIsEmpty(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	s := &session{threadID: "missing"}
	if report := s.ModelReport(); report.SelectedModel != "" || report.ReportedModel != "" {
		t.Fatalf("report = %+v, want empty", report)
	}
}
