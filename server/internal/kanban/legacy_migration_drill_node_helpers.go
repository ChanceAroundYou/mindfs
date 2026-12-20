package kanban

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func legacyMapRunflowNodeStatus(raw string) (status, pendingReason, diagnostic string) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pending", "":
		return "pending", "", ""
	case "queued":
		return "pending", "legacy_queued", ""
	case "waiting_user":
		return "pending", "legacy_waiting_user", ""
	case "running":
		return "running", "", ""
	case "unknown":
		return "pending", "legacy_unknown_requires_evidence",
			"legacy unknown node status needs evidence before recovery"
	case "success":
		return "success", "", ""
	case "fail", "failed":
		return "fail", "", ""
	case "skipped":
		return "skipped", "", ""
	case "cancelled":
		return "cancelled", "", ""
	default:
		return "pending", "legacy_status_unknown",
			fmt.Sprintf("unknown legacy node status %q mapped to pending", raw)
	}
}

func legacyNodeAttemptSortTime(row legacyNodeAttemptRow) time.Time {
	for _, raw := range []string{row.UpdatedAt, row.CreatedAt, row.StartedAt, row.FinishedAt} {
		if parsed, ok := legacyParseTime(raw); ok {
			return parsed
		}
	}
	return time.Time{}
}

func legacySameNodeAttemptRank(a, b legacyNodeAttemptRow) bool {
	return legacyNodeAttemptSortTime(a).Equal(legacyNodeAttemptSortTime(b)) &&
		a.Attempt == b.Attempt && a.Iteration == b.Iteration
}

func legacyNodeProjectionTimes(attempts []legacyNodeAttemptRow) (created, updated, started, finished string) {
	createdTime, updatedTime := time.Time{}, time.Time{}
	startedTime, finishedTime := time.Time{}, time.Time{}
	for _, row := range attempts {
		if parsed, ok := legacyParseTime(row.CreatedAt); ok {
			if created == "" || parsed.Before(createdTime) {
				created, createdTime = row.CreatedAt, parsed
			}
		}
		if parsed, ok := legacyParseTime(row.UpdatedAt); ok {
			if updated == "" || parsed.After(updatedTime) {
				updated, updatedTime = row.UpdatedAt, parsed
			}
		}
		if parsed, ok := legacyParseTime(row.StartedAt); ok {
			if started == "" || parsed.Before(startedTime) {
				started, startedTime = row.StartedAt, parsed
			}
		}
		if parsed, ok := legacyParseTime(row.FinishedAt); ok {
			if finished == "" || parsed.After(finishedTime) {
				finished, finishedTime = row.FinishedAt, parsed
			}
		}
	}
	if created == "" {
		created = attempts[0].CreatedAt
	}
	if updated == "" {
		updated = created
	}
	return created, updated, started, finished
}

func legacyNodeLastError(row legacyNodeAttemptRow) string {
	if strings.TrimSpace(row.UnknownReason) != "" {
		return strings.TrimSpace(row.UnknownReason)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(row.OutputJSON), &payload); err == nil {
		if text, ok := payload["error"].(string); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func legacyNodeJSONValue(raw string) any {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return map[string]any{"_legacy_invalid_json": raw}
	}
	if value == nil {
		return map[string]any{}
	}
	return value
}

func legacyNodeOutputJSON(raw string) string {
	value := legacyNodeJSONValue(raw)
	encoded, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func appendUniqueString(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
