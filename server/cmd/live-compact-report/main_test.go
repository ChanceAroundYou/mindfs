package main

import (
	"bytes"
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
