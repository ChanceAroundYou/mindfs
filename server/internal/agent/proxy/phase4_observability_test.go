package proxy

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestFirstForwardProxyToolReadbackSignalDedupeAndLedgerFields(t *testing.T) {
	archiveDir := filepath.Join(t.TempDir(), "context")
	s, err := NewServerWithLiveCompact(LiveCompactConfig{
		Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
		MinBodyBytes: 1, ArchiveDir: archiveDir, ArchiveEnabled: true,
		FirstForwardMinBytes: 4096, FirstForwardMinSavings: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	upstream, forwarded := startCaptureUpstream(t)
	s.RegisterSessionWithKey("ffp", upstream.URL, "session-ff-obs")

	text := firstForwardProxyText()
	initialBody := firstForwardMessagesBody(t, text)
	if status := proxyPOST(t, s, "/p/ffp/v1/messages", initialBody); status != http.StatusOK {
		t.Fatalf("initial status = %d", status)
	}
	first := forwarded()
	if !bytes.Contains(first, []byte(fold.PointerMarker)) {
		t.Fatalf("first request did not fold")
	}
	match := regexp.MustCompile(`archive=([^ \n"\\]+)`).FindStringSubmatch(string(first))
	if len(match) != 2 {
		t.Fatalf("pointer missing archive")
	}
	archivePath := match[1]
	archiveName := filepath.Base(archivePath)

	// A tool result that explicitly reads the owned archive is preserved
	// verbatim (never reclassified as foldable) and recorded once as a signal.
	toolBody := wireBody(t, []any{
		userText("please inspect the service log"),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_ff", "name": "Bash", "input": map[string]any{"command": "tail app.log"}},
		}},
		userToolResult("toolu_ff", text, false),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_rd", "name": "Read", "input": map[string]any{
				"file_path": archivePath, "offset": 0, "limit": 16,
			}},
		}},
		userToolResult("toolu_rd", "readback-hidden-body-marker", false),
	})
	if status := proxyPOST(t, s, "/p/ffp/v1/messages", toolBody); status != http.StatusOK {
		t.Fatalf("tool read status = %d", status)
	}
	second := forwarded()
	if !bytes.Contains(second, []byte("readback-hidden-body-marker")) {
		t.Fatalf("explicit tool read result was not preserved verbatim")
	}
	waitForLedgerRequests(t, s, "session-ff-obs", 2)
	rows := s.SessionFoldUsage("session-ff-obs")
	row := rows[1]
	if row.UncompactedBytes == 0 {
		t.Fatalf("uncompacted denominator missing: %+v", row)
	}
	if row.WireNetSavedBytes <= 0 || row.WireNetSavedBytes > row.UncompactedBytes {
		t.Fatalf("wire net saved bytes = %d (uncompacted %d)", row.WireNetSavedBytes, row.UncompactedBytes)
	}
	if row.NonCachedInputTokens != 100 || row.NonCachedInputSource != "response_usage" {
		t.Fatalf("non-cached input = %d/%q", row.NonCachedInputTokens, row.NonCachedInputSource)
	}
	// This fixture has a cache read but no cache-write field. Fresh input is not a measured rebuild.
	if row.AttributedRebuildTokens != -1 || row.AttributedRebuildSource != "missing_fields" {
		t.Fatalf("attributed rebuild = %d/%q", row.AttributedRebuildTokens, row.AttributedRebuildSource)
	}
	if row.FirstForward == nil || row.FirstForward.ReadBacks.ToolReads != 1 || row.FirstForward.ReadBacks.InterfaceReads != 0 {
		t.Fatalf("tool read stats = %+v", row.FirstForward)
	}

	// Repeating the same read-back range through a tool does not add a new signal.
	if status := proxyPOST(t, s, "/p/ffp/v1/messages", toolBody); status != http.StatusOK {
		t.Fatalf("repeat tool read status = %d", status)
	}
	waitForLedgerRequests(t, s, "session-ff-obs", 3)
	rows = s.SessionFoldUsage("session-ff-obs")
	reads := rows[2].FirstForward.ReadBacks
	if reads.ToolReads != 1 || reads.InterfaceReads != 0 || reads.UniqueReads != 1 || reads.DuplicateReads != 0 {
		t.Fatalf("duplicate tool read was not deduplicated: %+v", reads)
	}

	// The same archive/range via the interface counts as a duplicate unique key.
	status, rangeBody, _ := proxyRead(t, s,
		"/p/ffp/context/read?archive="+url.QueryEscape(archiveName)+"&offset=0&limit=16", nil)
	if status != http.StatusOK || string(rangeBody) != text[:16] {
		t.Fatalf("interface range read status=%d body=%q", status, rangeBody)
	}
	if status, fullBody, _ := proxyRead(t, s, "/p/ffp/context/read?archive="+url.QueryEscape(archiveName), nil); status != http.StatusOK || string(fullBody) != text {
		t.Fatalf("interface full read status=%d len=%d", status, len(fullBody))
	}
	if status := proxyPOST(t, s, "/p/ffp/v1/messages", toolBody); status != http.StatusOK {
		t.Fatalf("post-interface status = %d", status)
	}
	waitForLedgerRequests(t, s, "session-ff-obs", 4)
	rows = s.SessionFoldUsage("session-ff-obs")
	reads = rows[3].FirstForward.ReadBacks
	if reads.ToolReads != 1 || reads.InterfaceReads != 2 || reads.UniqueReads != 2 || reads.DuplicateReads != 1 {
		t.Fatalf("cross-source dedupe = %+v", reads)
	}

	// Persisted read-log replay reconstructs the same counters and carries no
	// tool output or archive contents.
	persisted := fold.LoadFirstForwardReadStats(archiveDir, "session-ff-obs")
	if persisted.ToolReads != 1 || persisted.InterfaceReads != 2 || persisted.UniqueReads != 2 || persisted.DuplicateReads != 1 {
		t.Fatalf("persisted stats = %+v", persisted)
	}
	readLogDir := filepath.Join(archiveDir, fold.FirstForwardReadLogDirName)
	entries, err := os.ReadDir(readLogDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("read log entries=%v err=%v", entries, err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(readLogDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"readback-hidden-body-marker", text[:64], "tail app.log"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("read log leaked content %q", secret)
			}
		}
	}
	if persisted.Reads+persisted.ToolReads != 3 {
		t.Fatalf("persisted total reads = %d interface + %d tool", persisted.Reads, persisted.ToolReads)
	}
}
