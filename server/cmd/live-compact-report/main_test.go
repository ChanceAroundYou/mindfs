package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestReportRequiresObservedMetadata(t *testing.T) {
	var buf bytes.Buffer
	for _, evidence := range []string{"simulated", "observed"} {
		line := `{"schema_version":1,"evidence":"` + evidence + `","session_bucket":"private-id","main_request":true,"harness":"codex","gate_decision":"fold","folds":{"changed":true,"fold_applied":true,"new_blocks":1}}`
		err := report(strings.NewReader(line), &buf)
		if evidence == "simulated" {
			if err == nil || buf.Len() != 0 {
				t.Fatal("accepted synthetic input")
			}
		} else if err != nil || strings.Contains(buf.String(), "private-id") || !strings.Contains(buf.String(), `"unlinked":1`) {
			t.Fatalf("legacy input: %v %s", err, buf.String())
		}
	}
}

func TestReportEqualWritePriceDoesNotRequireWriteCounter(t *testing.T) {
	oldRead, oldWrite := *readRatio, *writeRatio
	t.Cleanup(func() { *readRatio, *writeRatio = oldRead, oldWrite })
	// Responses includes cache reads in its input total but can omit cache writes.
	const input = `{"schema_version":1,"evidence":"observed","session_bucket":"x","main_request":true,"harness":"codex","route":"responses","process_epoch":5,"generation":1,"sample_sequence":1,"completed":true,"http_status":200,"actual_context_tokens":10000,"cache_state_after":"hot","cache_read_present":true,"usage":{"Source":"response","ContextTokens":10000,"CacheRead":9000,"RewriteTokens":1000}}
{"schema_version":1,"evidence":"observed","session_bucket":"x","main_request":true,"harness":"codex","route":"responses","process_epoch":5,"generation":1,"sample_sequence":2,"completed":true,"http_status":200,"actual_context_tokens":8000,"cache_state_after":"hot","cache_read_present":true,"usage":{"Source":"response","ContextTokens":8000,"CacheRead":6900,"RewriteTokens":1100},"cost":{"new_net_tokens":2000},"folds":{"changed":true,"fold_applied":true,"new_blocks":1}}`
	for _, write := range []float64{1, 1.25} {
		*readRatio, *writeRatio = 0.1, write
		var buf bytes.Buffer
		if err := report(strings.NewReader(input), &buf); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Scenario priceScenario `json:"simulated_price_sensitivity"`
		}
		if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		net, ok := result.Scenario.Net["codex"]
		if write == 1 && (!ok || net != 110 || result.Scenario.Batches["codex"] != 1) || write != 1 && (ok || result.Scenario.Batches["codex"] != 0) {
			t.Fatalf("write ratio=%v: net=%v present=%v", write, net, ok)
		}
	}
}
