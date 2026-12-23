package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
)

type replayFixture struct {
	name       string
	tool       string
	input      map[string]any
	user       string
	text       string
	wantFold   bool
	wantReason string
}

type replayMetrics struct {
	Name               string `json:"name"`
	BaselineBytes      int    `json:"baseline_full_request_bytes"`
	FirstForwardBytes  int    `json:"first_forward_request_bytes"`
	ReuseBytes         int    `json:"reuse_request_bytes"`
	ReadBacks          int    `json:"readbacks"`
	FirstForwardMicros int64  `json:"first_forward_micros"`
	ReuseMicros        int64  `json:"reuse_micros"`
	ReadBackMicros     int64  `json:"readback_micros"`
	Errors             int    `json:"errors"`
}

func replayFixtures() []replayFixture {
	repeatedLog := firstForwardProxyText()
	jsonRows := make([]string, 0, 220)
	for i := 0; i < 220; i++ {
		jsonRows = append(jsonRows, fmt.Sprintf(`{"id":%d,"name":"alpha","active":true}`, i))
	}
	largeJSON := "[" + strings.Join(jsonRows, ",") + "]"
	testBuild := make([]string, 0, 170)
	for i := 0; i < 150; i++ {
		testBuild = append(testBuild, fmt.Sprintf("--- PASS: TestCase%03d (0.01s) ok", i))
	}
	testBuild = append(testBuild, "--- FAIL: TestCase30 (0.02s)", "FAIL", "exit status 1")
	repeatedListing := strings.Repeat("/repo/src/component-alpha.ts\n/repo/src/component-alpha.ts\n/repo/src/component-beta.ts\n", 70)
	source := strings.Repeat("func handler(input string) error {\n\treturn nil\n}\n", 110)
	proof := strings.Repeat("Theorem: every finite group has an identity element.\nProof: take any element and multiply by its inverse.\n∎\n", 45)
	return []replayFixture{
		{name: "repeated_log", tool: "Bash", input: map[string]any{"command": "tail app.log"}, user: "inspect the service log", text: repeatedLog, wantFold: true},
		{name: "large_json", tool: "Bash", input: map[string]any{"command": "cat data.json"}, user: "inspect the response data", text: largeJSON, wantFold: true},
		{name: "test_build_output", tool: "Bash", input: map[string]any{"command": "go test ./..."}, user: "run the test suite", text: strings.Join(testBuild, "\n"), wantFold: true},
		{name: "repeated_listing", tool: "Grep", input: map[string]any{"pattern": "alpha", "path": "src"}, user: "search the source tree", text: repeatedListing, wantFold: true},
		{name: "source_code", tool: "Read", input: map[string]any{"file_path": "/repo/handler.go"}, user: "review the handler", text: source, wantFold: false, wantReason: fold.FirstForwardPreserveSource},
		{name: "math_proof", tool: "Bash", input: map[string]any{"command": "cat proof.txt"}, user: "check the proof", text: proof, wantFold: false, wantReason: fold.FirstForwardPreserveProof},
		{name: "user_full_request", tool: "Bash", input: map[string]any{"command": "tail app.log"}, user: "show me the full output verbatim", text: repeatedLog, wantFold: false, wantReason: fold.FirstForwardPreserveUser},
	}
}

func replayMessagesBody(t *testing.T, fixture replayFixture, callID string) []byte {
	t.Helper()
	return wireBody(t, []any{
		userText(fixture.user),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": callID, "name": fixture.tool, "input": fixture.input},
		}},
		userToolResult(callID, fixture.text, false),
	})
}

func TestFirstForwardOfflineReplayComparison(t *testing.T) {
	// Offline simulation boundary: every request goes through the real proxy
	// handler and a local httptest upstream, but there is no real LLM cache,
	// billing, network latency, or production traffic. Byte sizes are exact
	// wire sizes; timings are local single-process durations only.
	fixtures := replayFixtures()
	var captured []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100}}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	baseline, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOff, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer baseline.Close()
	enabled, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: t.TempDir(), ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer enabled.Close()

	totalErrors := 0
	totalSteps := 0
	var results []replayMetrics
	for index, fixture := range fixtures {
		token := fmt.Sprintf("replay%d", index)
		baseline.RegisterSessionWithKey(token, upstream.URL, "replay-session-"+token)
		enabled.RegisterSessionWithKey(token, upstream.URL, "replay-session-"+token)
		body := replayMessagesBody(t, fixture, fmt.Sprintf("toolu_replay_%d", index))
		metrics := replayMetrics{Name: fixture.name, BaselineBytes: len(body)}

		if status := proxyPOST(t, baseline, "/p/"+token+"/v1/messages", body); status != http.StatusOK {
			metrics.Errors++
			totalSteps++
		} else {
			metrics.BaselineBytes = len(captured)
		}
		totalSteps++

		start := time.Now()
		status := proxyPOST(t, enabled, "/p/"+token+"/v1/messages", body)
		metrics.FirstForwardMicros = time.Since(start).Microseconds()
		firstWire := append([]byte(nil), captured...)
		metrics.FirstForwardBytes = len(firstWire)
		if status != http.StatusOK {
			metrics.Errors++
		}

		afterFirstFold := strings.Contains(string(firstWire), fold.PointerMarker)
		if afterFirstFold != fixture.wantFold {
			metrics.Errors++
		}
		if !fixture.wantFold && !bytes.Equal(firstWire, body) {
			metrics.Errors++
		}
		if fixture.wantFold {
			archiveRE := regexp.MustCompile(`archive=([^ \n"\\]+)`)
			match := archiveRE.FindStringSubmatch(string(firstWire))
			if len(match) != 2 {
				metrics.Errors++
			} else {
				archiveName := match[1][strings.LastIndex(match[1], "/")+1:]
				readStart := time.Now()
				status, readBody, _ := proxyRead(t, enabled,
					"/p/"+token+"/context/read?archive="+archiveName, nil)
				metrics.ReadBackMicros = time.Since(readStart).Microseconds()
				metrics.ReadBacks++
				if status != http.StatusOK || string(readBody) != fixture.text {
					metrics.Errors++
				}
			}
		}

		reuseStart := time.Now()
		status = proxyPOST(t, enabled, "/p/"+token+"/v1/messages", body)
		metrics.ReuseMicros = time.Since(reuseStart).Microseconds()
		if status != http.StatusOK || !bytes.Equal(captured, firstWire) {
			metrics.Errors++
		}
		metrics.ReuseBytes = len(captured)
		totalErrors += metrics.Errors
		totalSteps += 3
		results = append(results, metrics)
	}
	errorRate := float64(totalErrors) / float64(totalSteps)
	for _, item := range results {
		t.Logf("replay %s baseline=%d first=%d reuse=%d reads=%d first_us=%d reuse_us=%d read_us=%d errors=%d",
			item.Name, item.BaselineBytes, item.FirstForwardBytes, item.ReuseBytes, item.ReadBacks,
			item.FirstForwardMicros, item.ReuseMicros, item.ReadBackMicros, item.Errors)
	}
	t.Logf("offline replay summary: fixtures=%d reads=%d errors=%d error_rate=%.4f boundary=local_simulation_only",
		len(results), countReplayReads(results), totalErrors, errorRate)
	if totalErrors != 0 {
		t.Fatalf("offline replay errors = %d", totalErrors)
	}
}

func countReplayReads(metrics []replayMetrics) int {
	reads := 0
	for _, item := range metrics {
		reads += item.ReadBacks
	}
	return reads
}
