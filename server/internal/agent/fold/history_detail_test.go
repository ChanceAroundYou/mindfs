package fold

import (
	"strings"
	"testing"
	"time"
)

func historyScan(body string, base HistoryPoint) HistoryProbe {
	p := HistoryProbe{Base: base}
	b := []byte(body)
	// Fixtures put the history array last.
	end := len(b) - 2
	p.scan(b, &Conversation{HistoryEnd: end})
	return p
}

func TestHistoryWhitespaceCapacity(t *testing.T) {
	base := historyScan(`{"model":"m","input":[{"role":"user","content":"hello"}]}`, HistoryPoint{})
	next := historyScan(`{ "model" : "m", "input" : [ { "role" : "user", "content" : "hello" }, {"role":"user","content":"next"} ]}`, base.Current)
	if next.Reason != "history_changed" || next.HistoryDetail != "format_only" || next.CapacityMatch != "whitespace" || next.Tail <= 0 {
		t.Fatalf("probe: %+v", next)
	}
	changed := historyScan(`{"model":"m","input":[{"role":"user","content":"other"}]}`, base.Current)
	if changed.CapacityMatch != "" || changed.HistoryDetail != "prefix_changed" {
		t.Fatalf("changed: %+v", changed)
	}
}

func TestHistoryDetailBranches(t *testing.T) {
	base := historyScan(`{"system":"s","tools":[1],"model":"m","input":[{"x":1},{"x":2}]}`, HistoryPoint{})
	tests := []struct{ body, detail string }{
		{`{"system":"s","tools":[1],"model":"m","input":[{"x":1}]}`, "shorter"},
		{`{"system":"s","tools":[1],"model":"m","input":[{"x":1},{"x":3}]}`, "prefix_changed"},
		{`{"system":"t","tools":[1],"model":"m","input":[{"x":1},{"x":2}]}`, "system_changed"},
		{`{"system":"s","tools":[2],"model":"m","input":[{"x":1},{"x":2}]}`, "tools_changed"},
		{`{"system":"s","tools":[1],"model":"n","input":[{"x":1},{"x":2}]}`, "parameters_changed"},
		{`{"system":"s","tools":[1],"model":"m","input":[{"x":1,"x":1},{"x":2}]}`, "ambiguous"},
	}
	for _, tc := range tests {
		p := historyScan(tc.body, base.Current)
		if p.HistoryDetail != tc.detail || p.CapacityMatch != "" {
			t.Errorf("%s: %+v", tc.detail, p)
		}
	}
	same := historyScan(`{"system":"s","tools":[1],"model":"m","input":[{"x":1},{"x":2}]}`, base.Current)
	if same.CapacityMatch != "strict" || same.HistoryDetail != "identical" {
		t.Fatalf("same: %+v", same)
	}
}

func TestHistoryReplayRepresentation(t *testing.T) {
	raw := []byte(`{"input":[{"x":"original"}]}`)
	wire := []byte(`{"input":[{"x":"pointer"}]}`)
	base := historyScan(string(raw), HistoryPoint{})
	base.verified(raw, wire, nil, nil, nil, -1)
	nextRaw := []byte(`{ "input" : [ {"x":"original"}, {"x":"new"} ]}`)
	next := historyScan(string(nextRaw), base.Current)
	if next.CapacityMatch != "" {
		t.Fatalf("unverified replay: %+v", next)
	}
	nextWire := []byte(`{ "input" : [ {"x":"pointer"}, {"x":"new"} ]}`)
	next.verified(nextRaw, nextWire, nil, nil, nil, -1)
	if next.CapacityMatch != "whitespace" || next.Reason != "history_changed" {
		t.Fatalf("replay: %+v", next)
	}
	missing := historyScan(string(nextRaw), base.Current)
	missing.verified(nextRaw, nextRaw, nil, nil, nil, -1)
	if missing.CapacityMatch != "" || missing.HistoryDetail != "representation_changed" {
		t.Fatalf("missing pointer: %+v", missing)
	}
}

func TestHistoryOpaqueTailAndExactBoundary(t *testing.T) {
	base := historyScan(`{"input":[{"x":1}]}`, HistoryPoint{})
	body := []byte(`{  "input" : [ {"x":1} , {"data":"opaque"} ]}`)
	end := len(body) - 2
	p := HistoryProbe{Base: base.Current}
	p.scan(body, &Conversation{HistoryEnd: end, Blocks: []Block{{Span: Span{Start: 25, End: len(body) - 3}, NonText: true}}})
	if p.HistoryDetail != "opaque_tail" || p.CapacityMatch != "" {
		t.Fatalf("opaque: %+v", p)
	}
	p = HistoryProbe{Base: base.Current}
	p.scan(body, &Conversation{HistoryEnd: end})
	f := formatHistory(body, end, 1)
	if p.Tail != EstimateByteTokens(body[f.cut:end]) || p.CapacityMatch != "whitespace" {
		t.Fatalf("tail: %+v", p)
	}
}

func TestHistoryLongAndFormatDifferences(t *testing.T) {
	const count = 10000
	var b strings.Builder
	b.WriteString(`{"input":[`)
	for i := 0; i < count; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"v":"long history"}`)
	}
	b.WriteString(`]}`)
	base := historyScan(b.String(), HistoryPoint{})
	next := strings.Replace(b.String(), `{"input":[`, `{ "input" : [ `, 1)
	next = strings.Replace(next, `]}`, `, {"v":"tail"} ]}`, 1)
	p := historyScan(next, base.Current)
	if p.CapacityMatch != "whitespace" || p.Tail <= 0 {
		t.Fatalf("long history: %+v", p)
	}
	for _, changed := range []string{
		strings.Replace(next, `"long history"`, `"long  history"`, 1),
		strings.Replace(next, `"v"`, `"\u0076"`, 1),
	} {
		q := historyScan(changed, base.Current)
		if q.CapacityMatch != "" {
			t.Fatalf("accepted changed value or escaped key: %+v", q)
		}
	}
}

func TestHistoryProbeDoesNotChangeEngine(t *testing.T) {
	engine, _ := previewEngine(t, gateConfig())
	body := previewBody(3)
	now := time.Now()
	a, err := engine.Fold(Request{Body: body, Session: newTestSession(), Preview: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	b, err := engine.Fold(Request{Body: body, Session: newTestSession(), Preview: true, Now: now, HistoryProbe: &HistoryProbe{}})
	if err != nil {
		t.Fatal(err)
	}
	if string(a.Body) != string(b.Body) || a.Verdict != b.Verdict || a.NewBlocks != b.NewBlocks || a.FoldedBlocks != b.FoldedBlocks {
		t.Fatalf("probe changed engine: %+v / %+v", a, b)
	}
}

func TestHistoryStrictRejectsNewForwardedRewrite(t *testing.T) {
	base := historyScan(`{"input":[{"x":"original"}]}`, HistoryPoint{})
	raw := []byte(`{"input":[{"x":"original"},{"x":"new"}]}`)
	p := historyScan(string(raw), base.Current)
	start := strings.Index(string(raw), `"original"`)
	change := Replacement{Span: Span{Start: start, End: start + len(`"original"`)}, Literal: `"pointer"`}
	wire := []byte(strings.Replace(string(raw), `"original"`, `"pointer"`, 1))
	p.verified(raw, wire, nil, nil, []Replacement{change}, start)
	if p.Reason != "ok" || p.CapacityMatch != "" || p.HistoryDetail != "representation_changed" {
		t.Fatalf("new rewrite: %+v", p)
	}
}
