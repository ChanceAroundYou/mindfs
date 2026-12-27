package fold

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func TestTurnArchiveOnlyPublishesVerifiedLocalResults(t *testing.T) {
	dir := t.TempDir()
	a := &fakeAdapter{toolName: "router_read_log", inputSummary: "{}"}
	base := newFirstForwardEngine(t, firstForwardTestConfig(), a, dir)
	text := firstForwardLogText(t, 180)
	body := firstForwardBody(t, text)
	engineFor := func(archive *TurnArchive) Outcome {
		out, err := base.ForTurn(archive).Fold(Request{Body: body, Session: newTestSession(), FoldAllowed: true})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	archive := NewTurnArchive("router_read_archive")
	defer archive.Close()
	if out := engineFor(archive); !bytes.Equal(out.Body, body) {
		t.Fatal("unregistered history was folded")
	}
	archive.Record("router_read_file", text)
	if engineFor(archive).Folded {
		t.Fatal("different tool admitted")
	}
	archive.Record(a.toolName, text)
	out := engineFor(archive)
	idRE := regexp.MustCompile("archive_id=([A-Za-z0-9]+)")
	match := idRE.FindSubmatch(out.Body)
	if !out.Folded || len(match) != 2 || !bytes.Contains(out.Body, []byte("router_read_archive")) || bytes.Contains(out.Body, []byte(dir)) || bytes.Contains(out.Body, []byte("shell")) {
		t.Fatalf("bad scoped card: %.240s", out.Body)
	}
	id := string(match[1])
	if got, ok := archive.Read(id); !ok || got != text {
		t.Fatal("missing original")
	}
	if again := engineFor(archive); !bytes.Equal(out.Body, again.Body) {
		t.Fatal("unstable reference")
	}
	other := NewTurnArchive("router_read_archive")
	other.Record(a.toolName, text)
	if !engineFor(other).Folded {
		t.Fatal("second turn could not fold")
	}
	if _, ok := other.Read(id); ok {
		t.Fatal("same content leaked across turns")
	}
	if _, ok := archive.Read("../" + id); ok {
		t.Fatal("path accepted")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected persistent archive: %v %v", entries, err)
	}
	a.toolName = "router_read_archive"
	if engineFor(archive).Folded {
		t.Fatal("read-back was folded again")
	}
	a.toolName = "router_read_log"
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { archive.Record(a.toolName, text); archive.Read(id) })
	}
	archive.Close()
	wg.Wait()
	if _, ok := archive.Read(id); ok || engineFor(archive).Folded {
		t.Fatal("closed turn still active")
	}
}

func TestTurnArchiveNoPublicationOnFailedSplice(t *testing.T) {
	text := firstForwardLogText(t, 180)
	archive := NewTurnArchive("router_read_archive")
	archive.Record("router_read_log", text)
	engine := newFirstForwardEngine(t, firstForwardTestConfig(), &fakeAdapter{toolName: "router_read_log", spliceErr: true}, t.TempDir()).ForTurn(archive)
	body := firstForwardBody(t, text)
	out, err := engine.Fold(Request{Body: body, Session: newTestSession(), FoldAllowed: true})
	if err == nil || !bytes.Equal(out.Body, body) || len(archive.published) != 0 {
		t.Fatal("failed rewrite left a readable archive")
	}
	archive.Record("router_read_log", strings.Repeat("a", 17<<20))
	if len(archive.ids) != 1 {
		t.Fatal("oversized result registered")
	}
}

func TestTurnArchiveHistoryAndRevocation(t *testing.T) {
	active := true
	a := NewGuardedTurnArchive("router_read_archive", func() bool { return active })
	defer a.Close()
	e := newTestEngine(t, &fakeAdapter{toolName: "project_inspect"}).ForTurn(a)
	a.Record("project_inspect", bigItem())
	req := Request{Body: firstForwardBody(t, bigItem()), Session: newTestSession(), FoldAllowed: true}
	for i := range 2 {
		out, err := e.Fold(req)
		if err != nil || out.StickyBlocks != i || !out.Folded || !bytes.Contains(out.Body, []byte("archive_id=")) {
			t.Fatalf("history %d failed: %v %+v", i, err, out.Verdict)
		}
	}
	active = false
	out, err := e.Fold(req)
	if err != nil || out.Folded || !bytes.Equal(out.Body, req.Body) {
		t.Fatal("revoked turn replayed a pointer")
	}
}
