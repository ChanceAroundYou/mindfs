package fold

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestFirstForwardMixedRuleDocumentRemainsVerbatim(t *testing.T) {
	var doc strings.Builder
	doc.WriteString("# Workspace operating rules\n\nA previous check passed after review of the boundary.\nThe coverage: field in a report describes a separate metric.\n")
	topics := []string{"ownership", "review", "routing", "verification", "handoff", "configuration", "diagnostics", "retention"}
	actions := []string{"inspect the relevant boundary before making changes", "record the observation with enough context for a reviewer", "keep independent work isolated until the outcome is understood", "compare the current state with the declared contract"}
	for i := 0; i < 55; i++ {
		fmt.Fprintf(&doc, "## Rule %03d: %s\nFor scenario %03d, %s. The responsible operator checks the affected component and explains the decision in the local notes.\n", i, topics[i%len(topics)], i, actions[(i/len(topics))%len(actions)])
	}
	text := doc.String()
	if len(text) < 9000 || len(text) > 20000 {
		t.Fatalf("fixture size = %d", len(text))
	}
	body := firstForwardBody(t, text)
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"cat rules.md; go test ./..."}`}
	cfg := firstForwardTestConfig()
	cfg.RailTokens = 1000000
	engine := newFirstForwardEngine(t, cfg, adapter, t.TempDir())
	out, err := engine.Fold(Request{Body: body, Session: newTestSession(), Now: time.Unix(100, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Body, body) || out.Folded {
		t.Fatalf("document replaced: bytes=%d folded=%v ledger=%+v pointer=%v", len(text), out.Folded, out.FirstForward, strings.Contains(string(out.Body), PointerMarker))
	}
}

func TestFirstForwardGoTestOutput(t *testing.T) {
	for _, text := range []string{
		"ok  example.org/project/pkg  0.123s\n?   example.org/project/cmd  [no test files]\nok  example.org/project/other  (cached)\n",
		"=== RUN   TestOne\n--- PASS: TestOne (0.00s)\nPASS\nok  example.org/project/pkg  0.123s\n",
		"BUILD SUCCESSFUL\n",
		"Test Suites: 2 passed, 2 total\nTests: 4 passed, 4 total\n",
		"================ 4 passed in 0.12s ================\n",
		"PASS\ncoverage: 87.5% of statements\nok  example.org/project/pkg  0.123s\n",
	} {
		got := ClassifyFirstForward(text, "", "Bash", `{"command":"go test ./..."}`)
		if !got.Safe || got.Category != FirstForwardTestBuildOutput {
			t.Errorf("Go output %q: %+v", text, got)
		}
	}
}

func TestFirstForwardLargeGoTestOutputArchives(t *testing.T) {
	var output strings.Builder
	for i := 0; i < 180; i++ {
		fmt.Fprintf(&output, "2026-12-29T10:00:00Z component %03d ready\nok  example.org/project/component%03d  0.123s\n", i, i)
	}
	text := output.String()
	adapter := &fakeAdapter{toolName: "Bash", inputSummary: `{"command":"go test ./..."}`}
	cfg := firstForwardTestConfig()
	cfg.RailTokens = 1000000
	engine := newFirstForwardEngine(t, cfg, adapter, t.TempDir())
	out, err := engine.Fold(Request{Body: firstForwardBody(t, text), Session: newTestSession(), Now: time.Unix(100, 0), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.FirstForward == nil || out.FirstForward.NewBlocks != 1 || out.FirstForward.Categories[FirstForwardTestBuildOutput] != 1 || !strings.Contains(string(out.Body), PointerMarker) {
		t.Fatalf("Go test output was not archived: %+v", out.FirstForward)
	}
}

func TestFirstForwardMixedProseAndResultIsNotTestOutput(t *testing.T) {
	text := "# Release rules\nA successful marker can be copied into an explanatory document.\n```text\nPASS\nok  example.org/project/pkg  0.123s\n```\n"
	got := ClassifyFirstForward(text, "", "Bash", `{"command":"go test ./..."}`)
	if got.Safe {
		t.Fatalf("mixed document classified as safe: %+v", got)
	}
}
