package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
)

// ReplayMetadataFile is a deterministic, read-only offline replay of metadata
// records. It never reconstructs a request body or claims a billing result:
// metadata has no prompt text, tool input, or full engine inputs. Records that
// came from a real engine can be grouped by session and re-emitted in their
// stable request order; every summary explicitly carries the evidence class.
func ReplayMetadataFile(r io.Reader) (MetadataReplaySummary, error) {
	var records []liveCompactMetadataRecord
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var record liveCompactMetadataRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return MetadataReplaySummary{}, fmt.Errorf("decode metadata record: %w", err)
		}
		if record.SchemaVersion != 1 || record.SessionBucket == "" || !record.MainRequest {
			return MetadataReplaySummary{}, fmt.Errorf("metadata record missing identity or main marker")
		}
		if record.Evidence != liveCompactEvidenceObserved {
			return MetadataReplaySummary{}, fmt.Errorf("unexpected evidence %q", record.Evidence)
		}
		records = append(records, record)
	}
	if err := scanner.Err(); err != nil {
		return MetadataReplaySummary{}, err
	}
	bySession := make(map[string][]liveCompactMetadataRecord)
	for _, record := range records {
		bySession[record.SessionBucket] = append(bySession[record.SessionBucket], record)
	}
	keys := make([]string, 0, len(bySession))
	for key := range bySession {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	summary := MetadataReplaySummary{SchemaVersion: 1, Evidence: liveCompactEvidenceReplay, Records: len(records), Sessions: len(keys), GateDecisions: map[string]int{}}
	for _, key := range keys {
		session := bySession[key]
		sort.SliceStable(session, func(i, j int) bool {
			return session[i].RequestSequence < session[j].RequestSequence
		})
		for _, record := range session {
			summary.GateDecisions[record.GateDecision]++
			if record.ActualContextTokens > 0 {
				summary.ObservedUsage++
			}
			if record.Folds.Changed {
				summary.ChangedRequests++
			}
			// Each record carries the cumulative drop count since process start.
			summary.ObserverDropped = max(summary.ObserverDropped, record.ObserverDropped)
		}
	}
	index := indexSamples(records)
	summary.Accounting = replayAccounting(records, index)
	summary.Followups = replayFoldFollowups(records, index)
	summary.Comparisons = replayComparisons(records)
	return summary, nil
}

// ReplayMetadataPath reads a metadata JSONL file without writing production
// data. It is kept behind an exported function rather than a CLI verb so the
// surface inventory remains unchanged.
func ReplayMetadataPath(path string) (MetadataReplaySummary, error) {
	file, err := os.Open(path)
	if err != nil {
		return MetadataReplaySummary{}, err
	}
	defer file.Close()
	return ReplayMetadataFile(file)
}

type MetadataReplaySummary struct {
	Accounting      []InputAccount             `json:"accounting,omitempty"`
	Comparisons     map[string]*FoldComparison `json:"comparisons,omitempty"`
	Followups       map[string]FoldFollowups   `json:"fold_followups,omitempty"`
	SchemaVersion   int                        `json:"schema_version"`
	Evidence        string                     `json:"evidence"`
	Records         int                        `json:"records"`
	Sessions        int                        `json:"sessions"`
	ObservedUsage   int                        `json:"observed_usage"`
	ChangedRequests int                        `json:"changed_requests"`
	ObserverDropped uint64                     `json:"observer_dropped"`
	GateDecisions   map[string]int             `json:"gate_decisions"`
}
