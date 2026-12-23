package fold

import (
	"encoding/json"
	"strings"
)

// Structured JSON classification is deliberately conservative. Only a large
// array of homogeneous records (or an object wrapping such an array) is treated
// as safely compactable JSON output; numeric-dominant record sets and keys that
// look like experimental measurements stay verbatim as research data; anything
// whose semantics are unclear is left to the unknown-content path.
func classifyStructuredJSON(text string) (safe bool, research bool, ok bool) {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return false, false, false
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return false, false, false
	}
	// Reject trailing non-whitespace after the first JSON value.
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return false, false, true
	}
	if jsonResearchValue(value, 0) {
		return false, true, true
	}
	records := jsonRecords(value)
	if len(records) < 3 {
		return false, false, true
	}
	homogeneous := true
	var firstKeys map[string]int
	for _, record := range records {
		keys, numericFields, scalarFields := recordShape(record)
		if keys == nil || len(keys) == 0 {
			homogeneous = false
			break
		}
		if firstKeys == nil {
			firstKeys = keys
		} else if !sameKeySet(firstKeys, keys) {
			homogeneous = false
			break
		}
		if numericFields >= 2 && scalarFields > 0 && numericFields*5 >= scalarFields*3 {
			return false, true, true
		}
	}
	if !homogeneous {
		return false, false, true
	}
	return true, false, true
}

func jsonRecords(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case map[string]any:
		var best []any
		for _, child := range typed {
			if list, ok := child.([]any); ok && len(list) > len(best) {
				best = list
			}
		}
		return best
	}
	return nil
}

func recordShape(record any) (map[string]int, int, int) {
	object, ok := record.(map[string]any)
	if !ok {
		if _, ok := record.(json.Number); ok {
			return nil, 1, 1
		}
		return nil, 0, 0
	}
	keys := make(map[string]int, len(object))
	numericFields := 0
	scalarFields := 0
	for key, raw := range object {
		keys[key] = 1
		switch value := raw.(type) {
		case json.Number:
			scalarFields++
			numericFields++
		case string, bool, nil:
			scalarFields++
		default:
			_ = value
		}
	}
	return keys, numericFields, scalarFields
}

func sameKeySet(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if _, ok := b[key]; !ok {
			return false
		}
	}
	return true
}

var researchJSONKeyHints = []string{
	"measure", "experiment", "trial", "observation", "sample", "sensor",
	"reading", "temperature", "pressure", "voltage", "resistance",
	"frequency", "wavelength", "intensity", "concentration", "absorb",
	"velocity", "acceleration", "energy", "force", "dose", "spectrum",
	"spectra", "calibration", "replicate", "uncertainty", "sigma",
	"实验", "测量", "观测", "样本", "试验", "温度", "压力", "电压", "浓度",
}

func jsonResearchValue(value any, depth int) bool {
	if depth > 6 {
		return false
	}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			lower := strings.ToLower(key)
			for _, hint := range researchJSONKeyHints {
				if strings.Contains(lower, hint) {
					return true
				}
			}
			if jsonResearchValue(child, depth+1) {
				return true
			}
		}
	case []any:
		limit := len(typed)
		if limit > 32 {
			limit = 32
		}
		for i := 0; i < limit; i++ {
			if jsonResearchValue(typed[i], depth+1) {
				return true
			}
		}
	}
	return false
}

// failureContextHidden reports whether a large output contains an error marker
// outside the head/tail excerpt the pointer card could safely show. If so the
// original must stay verbatim: an excerpt would hide the failure or its context.
func failureContextHidden(text string) bool {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	head, tail := pointerErrorHeadLines, pointerErrorTailLines
	if len(lines) <= head+tail {
		return false
	}
	for index, raw := range lines {
		if !failureMarkerLine(raw) {
			continue
		}
		if index >= head && index < len(lines)-tail {
			return true
		}
	}
	return false
}

// failureOutputNeedsFull additionally treats a large harness-flagged failure
// as unsafe to excerpt even when no textual marker was recognised.
func failureOutputNeedsFull(text string, failed bool) bool {
	if failureContextHidden(text) {
		return true
	}
	if !failed {
		return false
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	return len(lines) > 2*pointerErrorHeadLines
}

func failureMarkerLine(raw string) bool {
	line := strings.TrimSpace(raw)
	if line == "" {
		return false
	}
	lower := strings.ToLower(line)
	for _, prefix := range []string{
		"--- fail", "fail:", "failed", "fail ", "error:", "panic:",
		"fatal:", "exception:", "assertionerror", "traceback (most recent",
		"[stderr]", "exit status", "exit code", "✗", "build failure",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if lower == "fail" || lower == "failed" || strings.Contains(lower, "--- fail") {
		return true
	}
	return false
}
