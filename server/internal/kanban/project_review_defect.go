package kanban

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
)

// The text is evidence, not an instruction or a source identifier. Identity is
// derived from the path and an observed complete line, independent of later messages.
type projectReviewDefect struct {
	Requirement        string `json:"requirement"`
	Path               string `json:"path"`
	Actual             string `json:"actual"`
	Reason             string `json:"reason"`
	Identity           string `json:"identity,omitempty"`
	RequirementVersion string `json:"requirement_version,omitempty"`
}

func verifiedProjectReviewDefect(raw, request, latest string, base ProjectDeliveryBaseline, outputs []string) *projectReviewDefect {
	var receipt struct {
		Verdict         string               `json:"verdict"`
		Defect          *projectReviewDefect `json:"defect"`
		Findings        []string             `json:"findings"`
		EvidenceMissing []string             `json:"evidence_missing"`
	}
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Verdict != CompletionVerdictFail || receipt.Defect == nil || len(receipt.Findings) == 0 || len(receipt.EvidenceMissing) != 0 || base.Scope == "" || base.Inputs == "" || !base.Git {
		return nil
	}
	d := receipt.Defect
	if d.Identity != "" || d.RequirementVersion != "" || strings.TrimSpace(d.Requirement) == "" || !strings.Contains(request+"\n"+latest, d.Requirement) || d.Path == "" || filepath.Clean(d.Path) != d.Path || !projectScopeContains(base, d.Path) || strings.TrimSpace(d.Actual) == "" || strings.ContainsAny(d.Actual, "\r\n") {
		return nil
	}
	for _, output := range outputs {
		var page struct {
			Path     string `json:"path"`
			Content  string `json:"content"`
			Offset   int64  `json:"offset"`
			Next     int64  `json:"next_offset"`
			Size     int64  `json:"size"`
			Redacted bool   `json:"redacted"`
		}
		if json.Unmarshal([]byte(output), &page) != nil || page.Path != d.Path || page.Redacted {
			continue
		}
		parts := strings.Split(page.Content, "\n")
		for i, line := range parts {
			if line != d.Actual || (i == 0 && page.Offset != 0) || (i == len(parts)-1 && page.Next != page.Size) {
				continue
			}
			// Whitespace and reviewer wording cannot create a new fact.
			normalized := strings.Join(strings.Fields(line), " ")
			identity, _ := json.Marshal([]string{d.Path, normalized})
			d.Identity = projectPayloadHash(string(identity))
			d.RequirementVersion = projectIntakeDigest([]string{request, latest})
			return d
		}
	}
	return nil
}

func validProjectReviewDefectShape(raw json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false
		}
		name, ok := key.(string)
		if !ok || seen[name] || (name != "requirement" && name != "path" && name != "actual" && name != "reason") {
			return false
		}
		seen[name] = true
		var value string
		if dec.Decode(&value) != nil || strings.TrimSpace(value) == "" {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil && len(seen) == 4
}
