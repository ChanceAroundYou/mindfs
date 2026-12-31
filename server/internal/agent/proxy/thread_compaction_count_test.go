package proxy

import "testing"

func TestSignalCompactCountsRegisteredCodexCompletions(t *testing.T) {
	s, err := NewServerWithLiveCompact(codexFoldConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const threadID = "codex-thread-compaction-count"
	s.RegisterThread(threadID, "codex-session-compaction-count")
	// A real Codex request lazily opens this runtime before metadata is read.
	s.harnessRuntimeFor(harnessCodex)
	stateKey := threadStateKey(threadID)

	assertContext := func(wantCount, wantEpoch int, wantBoundary string) {
		t.Helper()
		ctx, ok := s.metadataRequestContext(stateKey)
		if !ok {
			t.Fatal("registered Codex thread has no metadata context")
		}
		if ctx.compactions != wantCount || ctx.epoch != wantEpoch || ctx.boundary != wantBoundary {
			t.Fatalf("metadata context = {compactions:%d epoch:%d boundary:%q}, want {%d %d %q}",
				ctx.compactions, ctx.epoch, ctx.boundary, wantCount, wantEpoch, wantBoundary)
		}
	}

	assertContext(0, 0, "steady")
	s.SignalCompact("unknown-codex-thread")
	assertContext(0, 0, "steady")

	s.SignalCompact(threadID)
	assertContext(1, 1, "post_compact")
	if !s.pendingColdFold(stateKey) {
		t.Fatal("first Codex completion must retain the pending cold-fold signal")
	}

	s.SignalCompact(threadID)
	assertContext(2, 2, "post_compact")
	if !s.pendingColdFold(stateKey) {
		t.Fatal("second Codex completion must retain the pending cold-fold signal")
	}
}
