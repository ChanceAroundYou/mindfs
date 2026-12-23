package proxy

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
)

func phase4RepeatedLog(lines int) string {
	var builder strings.Builder
	for i := 0; i < lines; i++ {
		builder.WriteString("[2026-12-23T10:00:00Z] worker started id=0xdeadbeefcafebabe\n")
	}
	return strings.TrimSuffix(builder.String(), "\n")
}

func TestFirstForwardOfflineCandidateThresholds(t *testing.T) {
	// Local simulation only: real proxy/first-forward code and local httptest
	// upstream, with no real model, cache billing, or network. Byte counts are
	// exact wire sizes; the timings below are single-process local durations and
	// are logged only, never used as production performance claims.
	fixtures := []struct {
		name string
		text string
	}{
		{name: "small_10k", text: phase4RepeatedLog(180)},
		{name: "medium_22k", text: phase4RepeatedLog(400)},
		{name: "large_38k", text: phase4RepeatedLog(700)},
	}
	candidates := []struct {
		name     string
		minBytes int
	}{
		{name: "4kiB", minBytes: 4096},
		{name: "16kiB", minBytes: 16384},
		{name: "32kiB", minBytes: 32768},
	}
	upstream, forwarded := startCaptureUpstream(t)
	servers := make(map[string]*Server, len(candidates))
	for _, candidate := range candidates {
		s, err := NewServerWithLiveCompact(LiveCompactConfig{
			Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1,
			MinBodyBytes: 1, ArchiveDir: t.TempDir(), ArchiveEnabled: true,
			FirstForwardMinBytes: candidate.minBytes, FirstForwardMinSavings: 1024,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		servers[candidate.name] = s
	}

	for _, fixture := range fixtures {
		if len(fixture.text) < 10*1024 {
			t.Fatalf("%s too small: %d", fixture.name, len(fixture.text))
		}
		for _, candidate := range candidates {
			token := "p4_" + fixture.name + "_" + candidate.name
			sessionKey := "session-p4-" + fixture.name + "-" + candidate.name
			s := servers[candidate.name]
			s.RegisterSessionWithKey(token, upstream.URL, sessionKey)
			body := replayMessagesBody(t, replayFixture{tool: "Bash", input: map[string]any{"command": "tail app.log"}, user: "inspect the service log", text: fixture.text}, "toolu_p4")
			start := time.Now()
			status := proxyPOST(t, s, "/p/"+token+"/v1/messages", body)
			elapsed := time.Since(start).Microseconds()
			if status != http.StatusOK {
				t.Fatalf("%s/%s status = %d", fixture.name, candidate.name, status)
			}
			wire := append([]byte(nil), forwarded()...)
			folded := bytes.Contains(wire, []byte(fold.PointerMarker))
			wantFold := len(fixture.text) >= candidate.minBytes
			if folded != wantFold {
				t.Fatalf("%s/%s folded=%v want=%v (text=%d threshold=%d)",
					fixture.name, candidate.name, folded, wantFold, len(fixture.text), candidate.minBytes)
			}
			readOK := true
			var readMicros int64
			saved := 0
			if folded {
				saved = len(body) - len(wire)
				match := regexp.MustCompile(`archive=([^ \n"\\]+)`).FindStringSubmatch(string(wire))
				if len(match) != 2 {
					t.Fatalf("%s/%s missing archive", fixture.name, candidate.name)
				}
				archiveName := match[1][strings.LastIndex(match[1], "/")+1:]
				readStart := time.Now()
				readStatus, readBody, _ := proxyRead(t, s,
					"/p/"+token+"/context/read?archive="+archiveName, nil)
				readMicros = time.Since(readStart).Microseconds()
				readOK = readStatus == http.StatusOK && string(readBody) == fixture.text
				if !readOK {
					t.Fatalf("%s/%s read-back mismatch", fixture.name, candidate.name)
				}
				waitForLedgerRequests(t, s, sessionKey, 1)
				row := s.SessionFoldUsage(sessionKey)[0]
				if row.UncompactedBytes != len(body) || row.WireNetSavedBytes != saved {
					t.Fatalf("%s/%s ledger denominator/wire saved = %d/%d, want %d/%d",
						fixture.name, candidate.name, row.UncompactedBytes, row.WireNetSavedBytes, len(body), saved)
				}
			}
			if folded && saved <= 0 {
				t.Fatalf("%s/%s folded without wire savings", fixture.name, candidate.name)
			}
			t.Logf("candidate threshold=%s fixture=%s input_bytes=%d forwarded_bytes=%d wire_saved_bytes=%d folded=%v read_ok=%v request_us=%d readback_us=%d boundary=local_simulation_only",
				candidate.name, fixture.name, len(body), len(wire), saved, folded, readOK, elapsed, readMicros)
		}
	}
}
