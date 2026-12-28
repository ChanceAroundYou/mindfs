package kanban

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"strings"
	"unicode/utf8"

	agenttypes "mindfs/server/internal/agent/types"
)

// The session key is derived from the action, not from review text. Never log
// the raw action, model output, file paths, tool arguments or error strings.
func checkReviewOutput(session string, stats *agenttypes.ReviewOutput, result RouterAgentResult, err error) ([]string, error) {
	stage, shape, size := "turn_error", "unavailable", 0
	defer func() {
		log.Printf("[project-review-output] session=%s %s stage=%s shape=%s bytes=%d", session, stats, stage, shape, size)
	}()
	if err != nil {
		return nil, err
	}
	if result.SessionKey != session {
		stage = "session_mismatch"
		return nil, errors.New("review session mismatch")
	}
	size = len(result.FinalText)
	stage, shape = "parsed", "object"
	findings, err := parseProjectReviewOutput(result.FinalText)
	if err != nil {
		stage = "parse_error"
		shape = reviewOutputShape(result.FinalText)
	}
	return findings, err
}

// Diagnostics only. Never return a fragment to the receipt parser.
func reviewOutputShape(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "empty"
	}
	if !utf8.ValidString(raw) {
		return "invalid"
	}
	d := json.NewDecoder(strings.NewReader(raw))
	var v json.RawMessage
	count := 0
	for {
		err := d.Decode(&v)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "invalid"
		}
		if v[0] != '{' {
			return "non_object"
		}
		count++
	}
	if count > 1 {
		return "multiple_objects"
	}
	return "object"
}
