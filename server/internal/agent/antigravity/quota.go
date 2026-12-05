// Package antigravity reads account quota information from the official `agy`
// CLI. The CLI exposes the same two windows per model group as Codex
// (weekly + five hour) through the local `/quota` slash command; there is no
// upstream API or ACP method for it, so the command output is the source of
// truth.
package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Options carries the node-local agent definition needed to run `agy`.
type Options struct {
	AgentName string
	Command   string
	Env       map[string]string
}

// Window is one quota window. UsedPercent follows the Codex rate-limit shape
// (the CLI prints the remaining percentage, so it is converted here).
type Window struct {
	ID                 string `json:"id"`
	Label              string `json:"label,omitempty"`
	UsedPercent        int    `json:"used_percent"`
	WindowDurationMins int    `json:"window_duration_mins,omitempty"`
	ResetsAt           int64  `json:"resets_at,omitempty"`
}

// Bucket groups the windows of one model family (for example "Gemini Models"
// or "Claude and GPT models").
type Bucket struct {
	Name    string   `json:"name"`
	Windows []Window `json:"windows"`
}

// Quota is the payload returned to the web UI.
type Quota struct {
	Available bool     `json:"available"`
	Buckets   []Bucket `json:"buckets"`
	FetchedAt int64    `json:"fetched_at"`
}

const (
	quotaTimeout          = 25 * time.Second
	weeklyDurationMinutes = 7 * 24 * 60
	fiveHourDurationMins  = 5 * 60
)

// FetchQuota runs `agy -p /quota` and parses the account quota windows.
func FetchQuota(ctx context.Context, opts Options) (Quota, error) {
	command := strings.TrimSpace(opts.Command)
	if command == "" {
		command = "agy"
	}
	if _, err := exec.LookPath(command); err != nil {
		return Quota{}, fmt.Errorf("antigravity command not found: %s: %w", command, err)
	}
	runCtx, cancel := context.WithTimeout(ctx, quotaTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, command, "-p", "/quota")
	cmd.Env = os.Environ()
	for key, value := range opts.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return Quota{}, fmt.Errorf("read antigravity quota: %s", detail)
	}

	quota := ParseQuotaOutput(string(out))
	if len(quota.Buckets) == 0 {
		return Quota{}, errors.New("antigravity quota output is empty")
	}
	quota.FetchedAt = time.Now().Unix()
	return quota, nil
}

// ParseQuotaOutput parses the tab-separated `/quota` output:
//
//	Gemini Models\tWeekly Limit Remaining\t76%\t2026-12-11T07:02:31Z
//
// The reset column is an RFC3339 timestamp; the CLI prints the Unix epoch when
// a window has no scheduled reset, which is normalized to "no reset".
func ParseQuotaOutput(raw string) Quota {
	buckets := make([]Bucket, 0, 2)
	index := make(map[string]int, 2)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 3 {
			continue
		}
		name := strings.TrimSpace(fields[0])
		label := strings.TrimSpace(fields[1])
		remaining, ok := parsePercent(fields[2])
		if !ok || name == "" || label == "" {
			continue
		}
		windowID, duration := windowKind(label)
		window := Window{
			ID:                 windowID,
			Label:              label,
			UsedPercent:        clampPercent(int(100 - remaining + 0.5)),
			WindowDurationMins: duration,
		}
		if len(fields) >= 4 {
			window.ResetsAt = parseResetsAt(fields[3])
		}
		position, ok := index[name]
		if !ok {
			position = len(buckets)
			index[name] = position
			buckets = append(buckets, Bucket{Name: name})
		}
		buckets[position].Windows = append(buckets[position].Windows, window)
	}
	return Quota{Available: len(buckets) > 0, Buckets: buckets}
}

func parsePercent(raw string) (float64, bool) {
	value := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "%"))
	number, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, false
	}
	return number, true
}

func clampPercent(value int) int {
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}

func windowKind(label string) (string, int) {
	lower := strings.ToLower(label)
	switch {
	case strings.Contains(lower, "five hour"), strings.Contains(lower, "five-hour"), strings.Contains(lower, "5 hour"):
		return "five_hour", fiveHourDurationMins
	case strings.Contains(lower, "weekly"), strings.Contains(lower, "week"):
		return "weekly", weeklyDurationMinutes
	default:
		return slug(label), 0
	}
}

func slug(label string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(label) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ', r == '-', r == '_':
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func parseResetsAt(raw string) int64 {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return 0
	}
	if parsed.Year() <= 1970 {
		return 0
	}
	return parsed.Unix()
}
