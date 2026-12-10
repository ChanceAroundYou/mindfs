package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	types "mindfs/server/internal/agent/types"
)

// ModelReport rebuilds the one-shot dispatch receipt from the harness's own
// account of the turn.
//
// The claude SDK drops the per-message model field, so the name the gateway
// actually served only exists in the CLI transcript (assistant.message.model).
// The init message gives the selector the CLI acknowledged and
// result.modelUsage is the fallback self-report when the transcript is not
// readable. This mirrors the legacy claude adapter's sources exactly.
func (s *session) ModelReport() types.ModelReport {
	s.mu.RLock()
	selected := strings.TrimSpace(s.initModel)
	resultModel := strings.TrimSpace(s.resultModel)
	s.mu.RUnlock()

	report := types.ModelReport{
		SelectedModel:       selected,
		SelectedModelSource: "claude.stream_json.system.init.model",
	}
	if reported := s.transcriptReportedModel(); reported != "" {
		report.ReportedModel = reported
		report.ReportedModelSource = "claude.stream_json.assistant.message.model"
	} else if resultModel != "" {
		report.ReportedModel = resultModel
		report.ReportedModelSource = "claude.stream_json.result.modelUsage"
	}
	return report
}

// transcriptReportedModel returns the model on the last main-agent assistant
// entry in the CLI transcript. Sidechain (subagent) entries are skipped: their
// model is the subagent's, not the one serving this turn.
func (s *session) transcriptReportedModel() string {
	sessionID := s.SessionID()
	rootPath := strings.TrimSpace(s.rootPath)
	if sessionID == "" || rootPath == "" {
		return ""
	}
	path := filepath.Join(s.claudeProjectsDir(), claudeProjectDirName(rootPath), sessionID+".jsonl")
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()

	model := ""
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 || !bytes.Contains(raw, []byte(`"assistant"`)) {
			continue
		}
		var line modelTranscriptLine
		if json.Unmarshal(raw, &line) != nil {
			continue
		}
		if line.Type != "assistant" || line.IsSidechain {
			continue
		}
		if name := strings.TrimSpace(line.Message.Model); name != "" {
			model = name
		}
	}
	return model
}

type modelTranscriptLine struct {
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	Message     struct {
		Model string `json:"model"`
	} `json:"message"`
}
