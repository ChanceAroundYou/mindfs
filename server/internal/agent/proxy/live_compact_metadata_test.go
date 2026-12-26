package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
)

func readLiveCompactMetadata(t *testing.T, dir string, want int) []liveCompactMetadataRecord {
	t.Helper()
	path := filepath.Join(metadataDirForArchive(dir), liveCompactMetadataFileName)
	deadline := time.Now().Add(3 * time.Second)
	for {
		file, err := os.Open(path)
		if err == nil {
			var records []liveCompactMetadataRecord
			scanner := bufio.NewScanner(file)
			for scanner.Scan() {
				var record liveCompactMetadataRecord
				if decodeErr := json.Unmarshal(scanner.Bytes(), &record); decodeErr == nil {
					records = append(records, record)
				}
			}
			_ = file.Close()
			if len(records) >= want {
				return records
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("metadata records fewer than %d at %s", want, path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitLiveCompactMetadata(t *testing.T, dir string, want int) []liveCompactMetadataRecord {
	t.Helper()
	path := filepath.Join(metadataDirForArchive(dir), liveCompactMetadataFileName)
	deadline := time.Now().Add(3 * time.Second)
	for {
		file, err := os.Open(path)
		if err == nil {
			var records []liveCompactMetadataRecord
			scanner := bufio.NewScanner(file)
			for scanner.Scan() {
				var record liveCompactMetadataRecord
				if decodeErr := json.Unmarshal(scanner.Bytes(), &record); decodeErr == nil {
					records = append(records, record)
				}
			}
			_ = file.Close()
			if len(records) >= want {
				return records
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("metadata completed records fewer than %d at %s", want, path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLiveCompactMetadataCoversUnfoldedMainRequestWithoutPrivateContent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "context")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, phase1MessagesStream(110000, 0, 80000))
	}))
	defer upstream.Close()

	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactShadow, ArchiveDir: dir, MinBodyBytes: 1 << 30,
		KeepRounds: 1, RailTokens: 10_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithKey("secret-token-7f13", upstream.URL, "secret-session-key-9c22")
	body := wireBody(t, []any{
		userText("private-user-prompt-2b51"),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_private_64aa", "name": "Read", "input": map[string]any{"file_path": "/private/repo/secret.go"}},
		}},
		userToolResult("toolu_private_64aa", "private-tool-output-d19e", false),
	})
	if status := proxyPOST(t, s, "/p/secret-token-7f13/v1/messages", body); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}

	records := waitLiveCompactMetadata(t, dir, 1)
	record := records[0]
	if record.SchemaVersion != 1 || record.Evidence != liveCompactEvidenceObserved || !record.MainRequest || record.Route != liveCompactRouteMessages {
		t.Fatalf("identity = %+v", record)
	}
	if record.WindowTokens != 200000 || record.WindowSource != fold.WindowSourceFallback {
		t.Fatalf("window = %d/%s", record.WindowTokens, record.WindowSource)
	}
	if record.EstimatedTokens <= 0 || record.ActualContextTokens != 190000 || record.TokenSource != "response_usage" {
		t.Fatalf("tokens = %+v", record)
	}
	if record.GateDecision == "" || record.ProtectedBytes < 0 || record.CandidateBytes < 0 {
		t.Fatalf("plan/gate = %+v", record)
	}
	if !record.CacheReadPresent || record.CacheWritePresent != true || record.UsageProvenance != fold.UsageProvenanceRelay {
		t.Fatalf("cache presence read=%v write=%v provenance=%s", record.CacheReadPresent, record.CacheWritePresent, record.UsageProvenance)
	}
	if record.CacheStateAfter != fold.CacheHot || record.Usage.CacheRead != 80000 || !record.Completed {
		t.Fatalf("response/cache = %+v", record)
	}
	raw, err := os.ReadFile(filepath.Join(metadataDirForArchive(dir), liveCompactMetadataFileName))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		"secret-token-7f13", "secret-session-key-9c22", "private-user-prompt-2b51",
		"/private/repo/secret.go", "private-tool-output-d19e", "toolu_private_64aa",
	} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("metadata leaked %q: %s", secret, raw)
		}
	}
}

func TestLiveCompactMetadataRecordsFoldedFirstForwardAndCompactionBoundary(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "context")
	upstream, _ := startCaptureUpstream(t)
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, ArchiveDir: dir, ArchiveEnabled: true, MinBodyBytes: 1,
		KeepRounds: 1, MinBlockTokens: 10, RailTokens: -1, KeepTailTokens: 1,
		MinFoldBytes: 1, MaxFoldBytes: 1 << 20, LargeBlockTokens: 1 << 20,
		FirstForwardMinBytes: 1, FirstForwardMinSavings: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithKey("tok-ff", upstream.URL, "session-ff-meta")
	s.mu.Lock()
	s.sessions["tok-ff"].live.compactionEpoch = 3
	s.sessions["tok-ff"].compactions = 2
	s.sessions["tok-ff"].live.pendingColdFold = true
	s.sessions["tok-ff"].live.pendingColdFoldAt = time.Now()
	s.mu.Unlock()
	body := replayMessagesBody(t, replayFixture{
		user: "inspect the output", tool: "Bash", input: map[string]any{"command": "tail app.log"},
		text: firstForwardProxyText(),
	}, "toolu_meta_ff")
	if status := proxyPOST(t, s, "/p/tok-ff/v1/messages", body); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if status, _, _ := proxyRead(t, s, "/p/tok-ff/context/read?archive=invalid.txt", nil); status == http.StatusOK {
		t.Fatal("invalid read-back succeeded")
	}
	s.mu.Lock()
	s.sessions["tok-ff"].live.cacheUnknown = false
	s.sessions["tok-ff"].live.lastCacheState = fold.CacheHot
	s.mu.Unlock()
	if status := proxyPOST(t, s, "/p/tok-ff/v1/messages", body); status != http.StatusOK {
		t.Fatalf("second status = %d", status)
	}
	record := waitLiveCompactMetadata(t, dir, 2)[0]
	if record.CompactionEpoch != 3 || record.CompactionCount != 2 || record.CompactionBoundary != "post_compact" {
		t.Fatalf("compaction boundary = %+v", record)
	}
	if record.Folds.FirstForwardNew == 0 || !record.Folds.Changed || record.Folds.FoldApplied {
		t.Fatalf("fold accounting = %+v", record.Folds)
	}
	if record.EstimateSource == "" || record.Cost.EstimatedRebuildSource == "" {
		t.Fatalf("cost/reason sources = %+v", record)
	}
	second := waitLiveCompactMetadata(t, dir, 2)[1]
	if second.CompactionEpoch != 3 || second.CacheStateBefore != fold.CacheHot {
		t.Fatalf("second compaction boundary = %+v", second)
	}
}

func TestLiveCompactMetadataDistinctSessionsStayIsolated(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow, ArchiveDir: dir, MinBodyBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, phase1MessagesStream(500, 0, 30000))
	}))
	defer upstream.Close()
	s.RegisterSessionWithKey("meta-a", upstream.URL, "session-a")
	s.RegisterSessionWithKey("meta-b", upstream.URL, "session-b")
	for _, token := range []string{"meta-a", "meta-b"} {
		if status := proxyPOST(t, s, "/p/"+token+"/v1/messages", []byte(`{"messages":[]}`)); status != http.StatusOK {
			t.Fatalf("%s status = %d", token, status)
		}
	}
	records := waitLiveCompactMetadata(t, dir, 2)
	if records[0].SessionBucket == records[1].SessionBucket {
		t.Fatalf("sessions shared metadata bucket: %+v", records)
	}
	if records[0].RequestSequence == records[1].RequestSequence {
		t.Fatalf("concurrent session sequence reused: %+v", records)
	}
}

func TestLiveCompactMetadataQueueIsBoundedAndCountsDrops(t *testing.T) {
	observer := &liveCompactMetadataObserver{
		queue: make(chan liveCompactMetadataRecord, 1),
	}
	if !observer.enqueue(liveCompactMetadataRecord{RequestSequence: 1}) {
		t.Fatal("first record must fit")
	}
	if observer.enqueue(liveCompactMetadataRecord{RequestSequence: 2}) {
		t.Fatal("second record must be dropped at capacity")
	}
	if got := observer.droppedCount(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
	}
}

func TestLiveCompactMetadataFileIsBoundedByRows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "context")
	observer := newLiveCompactMetadataObserver(dir, 8, 3)
	for i := 0; i < 6; i++ {
		observer.enqueue(liveCompactMetadataRecord{SchemaVersion: 1, RequestSequence: uint64(i + 1)})
	}
	observer.close()
	records := waitLiveCompactMetadata(t, dir, 3)
	if len(records) != 3 || records[0].RequestSequence != 4 || records[2].RequestSequence != 6 {
		t.Fatalf("retained records = %+v", records)
	}
}

func TestLiveCompactMetadataConcurrentRequestsKeepDistinctEventIDs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactShadow, ArchiveDir: dir, MinBodyBytes: 1 << 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, phase1MessagesStream(1000, 0, 60000))
	}))
	defer upstream.Close()
	s.RegisterSessionWithKey("concurrent-meta", upstream.URL, "concurrent-session")
	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- postMessagesConcurrent(s, "concurrent-meta", []byte(`{"messages":[]}`))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	records := waitLiveCompactMetadata(t, dir, workers)
	seen := make(map[uint64]bool, workers)
	for _, record := range records {
		if seen[record.RequestSequence] {
			t.Fatalf("duplicate request sequence %d", record.RequestSequence)
		}
		seen[record.RequestSequence] = true
	}
}

func TestLiveCompactMetadataResponsesRouteRecordsMainRequest(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactShadow, ArchiveDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, codexStreamWithUsage(130000, 90000, 12))
	}))
	defer upstream.Close()
	s.RegisterProvider("llmux", upstream.URL+"/v1")
	s.RegisterThread("thread-meta", "session-meta")
	if status := postProviderWithHeader(t, s, "/c/llmux/v1/responses", "thread-meta", codexTestBody()); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	record := waitLiveCompactMetadata(t, dir, 1)[0]
	if record.Route != liveCompactRouteResponses || record.Harness != harnessCodex {
		t.Fatalf("route/harness = %+v", record)
	}
	if !record.CacheReadPresent || record.CacheWritePresent != false || record.UsageProvenance != fold.UsageProvenanceRelay {
		t.Fatalf("cache presence read=%v write=%v provenance=%s", record.CacheReadPresent, record.CacheWritePresent, record.UsageProvenance)
	}
	if record.ActualContextTokens != 130000 || record.Usage.CacheRead != 90000 || !record.Completed {
		t.Fatalf("response accounting = %+v", record)
	}
	if record.SessionBucket == "thread-meta" || strings.Contains(record.SessionBucket, "session-meta") {
		t.Fatalf("identity leaked in bucket %q", record.SessionBucket)
	}
}

func TestReplayMetadataFileKeepsSessionsOrderedAndDistinguishesEvidence(t *testing.T) {
	input := strings.Join([]string{
		`{"schema_version":1,"evidence":"observed","session_bucket":"a","request_sequence":2,"main_request":true,"gate_decision":"fold","actual_context_tokens":200}`,
		`{"schema_version":1,"evidence":"observed","session_bucket":"b","request_sequence":1,"main_request":true,"gate_decision":"below-rail","actual_context_tokens":100}`,
		`{"schema_version":1,"evidence":"observed","session_bucket":"a","request_sequence":1,"main_request":true,"gate_decision":"fold","actual_context_tokens":-1}`,
	}, "\n")
	summary, err := ReplayMetadataFile(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if summary.Evidence != liveCompactEvidenceReplay || summary.Records != 3 || summary.Sessions != 2 {
		t.Fatalf("summary identity = %+v", summary)
	}
	if summary.GateDecisions["fold"] != 2 || summary.GateDecisions["below-rail"] != 1 || summary.ObservedUsage != 2 {
		t.Fatalf("summary counters = %+v", summary)
	}
	if _, err := ReplayMetadataFile(strings.NewReader(`{"schema_version":1,"evidence":"simulated"}`)); err == nil {
		t.Fatal("simulated metadata must not be accepted as exact replay")
	}
}

func TestMetadataDropsAreNotSummedPerRequest(t *testing.T) {
	line := `{"schema_version":1,"evidence":"observed","session_bucket":"a","request_sequence":1,"main_request":true,"observer_dropped":3}`
	got, err := ReplayMetadataFile(strings.NewReader(line + "\n" + strings.Replace(line, "sequence\":1", "sequence\":2", 1)))
	if err != nil || got.ObserverDropped != 3 || got.Evidence == "exact_replay" {
		t.Fatalf("metadata evidence=%+v err=%v", got, err)
	}
}

func TestMetadataCapsBytesOnRestart(t *testing.T) {
	dir := t.TempDir()
	for pass := 0; pass < 2; pass++ {
		o := newLiveCompactMetadataObserver(dir, 64, 10000)
		for i := 0; i < 22; i++ {
			o.enqueue(liveCompactMetadataRecord{RequestSequence: uint64(i + 1), PolicyReason: strings.Repeat("x", 220000)})
		}
		o.close()
	}
	info, err := os.Stat(filepath.Join(metadataDirForArchive(dir), liveCompactMetadataFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > liveCompactMetadataMaxBytes {
		t.Fatalf("metadata over cap: %d", info.Size())
	}
}
