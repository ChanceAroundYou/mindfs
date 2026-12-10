package codex

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	types "mindfs/server/internal/agent/types"
)

// ModelReport reads codex's own session metadata for the thread. The app-server
// event stream carries no model, so the rollout is the only place the executable
// records what it actually ran — the same source the legacy adapter used.
func (s *session) ModelReport() types.ModelReport {
	threadID := strings.TrimSpace(s.SessionID())
	if threadID == "" {
		return types.ModelReport{}
	}
	model, source := codexRolloutModel(threadID)
	if model == "" {
		return types.ModelReport{}
	}
	return types.ModelReport{
		SelectedModel:       model,
		SelectedModelSource: source,
		ReportedModel:       model,
		ReportedModelSource: source,
	}
}

// codexRolloutModel finds the rollout file for threadID and reads the model from
// its session_meta line. provenance.model is the -m value the executable used;
// payload.model is the fallback for older rollout schemas.
func codexRolloutModel(threadID string) (string, string) {
	root := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", ""
		}
		root = filepath.Join(home, ".codex")
	}
	var found string
	_ = filepath.WalkDir(filepath.Join(root, "sessions"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".jsonl") && strings.Contains(entry.Name(), threadID) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	if found == "" {
		return "", ""
	}
	file, err := os.Open(found)
	if err != nil {
		return "", ""
	}
	defer file.Close()

	buf := make([]byte, 64<<10)
	n, _ := file.Read(buf)
	first := string(buf[:n])
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	var meta struct {
		Payload struct {
			Model            string `json:"model"`
			BaseInstructions struct {
				Provenance struct {
					Model string `json:"model"`
				} `json:"provenance"`
			} `json:"base_instructions"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(first), &meta) != nil {
		return "", ""
	}
	if model := strings.TrimSpace(meta.Payload.BaseInstructions.Provenance.Model); model != "" {
		return model, "codex.rollout.session_meta.base_instructions.provenance.model"
	}
	if model := strings.TrimSpace(meta.Payload.Model); model != "" {
		return model, "codex.rollout.session_meta.model"
	}
	return "", ""
}
