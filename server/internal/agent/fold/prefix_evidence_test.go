package fold

import (
	"bytes"
	"testing"
)

func TestMeasuredPrefixResolvesOpaqueSuffix(t *testing.T) {
	old := []byte(`{"input":[{"type":"reasoning","data":"old"}],"model":"m"}`)
	body := bytes.Replace(old, []byte("]"), []byte(`,{"output":"some text"},{"type":"reasoning","data":"opaque"}]`), 1)
	end := bytes.IndexByte(old, ']')
	cut := bytes.Index(body, []byte(`"some text"`))
	opaque := bytes.Index(body, []byte(`{"type":"reasoning","data":"opaque"`))
	stamp := testPrefixStamp(old, end, nil)
	evidence := PrefixHistory{}
	evidence.Observe(stamp, 90000)
	session := &Session{LastContext: 100000, LastCacheRead: 98000, CacheState: CacheHot, Prefixes: evidence}
	cfg := Config{}
	budget := Budget{MinNetTokens: 8192, rebuildWeight: 1}
	for _, tc := range []struct {
		name   string
		change func([]byte)
		want   bool
	}{
		{"match", func([]byte) {}, true},
		{"changed history", func(b []byte) { b[bytes.Index(b, []byte("old"))] = 'X' }, false},
		{"changed settings", func(b []byte) { b[len(b)-3] = 'q' }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := bytes.Clone(body)
			tc.change(b)
			p := &rebuildProfile{body: b, blocks: []Block{{Span: Span{Start: opaque, End: len(b) - 15}, NonText: true}}}
			p.bindPrefixes(b, bytes.IndexByte(b, ']'), nil, nil, session)
			got := selectItems(cfg, session, PolicyNetSavings, len(b), []selectionItem{{start: cut, width: 45000, net: 10000}}, budget, p)
			if tc.want && (got.Rejected || got.RebuildSource != RebuildSourceMeasuredPrefix || got.RebuildTokens != 10000) {
				t.Fatalf("no measured prefix: %+v", got)
			}
			if !tc.want && (!got.Rejected || got.Rejections.RebuildNonTextUnknown != 1) {
				t.Fatalf("mismatch accepted: %+v", got)
			}
			if _, _, _, ok := estimateRebuildTokensWithProfile(len(b), end-1, 10000, session, p); ok {
				t.Fatal("cut precedes observed prefix")
			}
			if _, _, _, ok := estimateRebuildTokensWithProfile(len(b), opaque+2, 10000, session, p); ok {
				t.Fatal("cut is inside opaque data")
			}
		})
	}
}

func TestPrefixEvidenceTracksForwardedLiterals(t *testing.T) {
	b := []byte(`{"input":["old"]}`)
	end := bytes.IndexByte(b, ']')
	sticky := []Replacement{{Span: Span{Start: 10, End: 15}, Literal: `"pointer"`}}
	stamp := testPrefixStamp(b, end, sticky)
	h := PrefixHistory{}
	h.Observe(stamp, 10000)
	for _, match := range []bool{true, false} {
		p := &rebuildProfile{body: b, blocks: []Block{{Span: Span{Start: 10, End: 15}, NonText: true}}}
		s := &Session{CacheState: CacheHot, LastContext: 12000, LastCacheRead: 11000, Prefixes: h}
		if !match {
			sticky[0].Literal = `"changed"`
		}
		p.bindPrefixes(b, end, sticky, nil, s)
		if (len(p.matched) > 0) != match {
			t.Fatalf("unexpected match %t", match)
		}
	}
}

func TestFeedbackOnlyDefersOrdinaryHotFolds(t *testing.T) {
	s := &Session{LastContext: 100000, LastCacheRead: 90000, CacheState: CacheHot, DeferOrdinary: true}
	items := []selectionItem{{width: 9000, net: 10000, start: 9000}}
	ordinary := selectItems(Config{}, s, PolicyNetSavings, 10000, items, Budget{rebuildWeight: 1}, nil)
	if !ordinary.Rejected || ordinary.DelayReason != DelayRecentLoss {
		t.Fatalf("ordinary=%+v", ordinary)
	}
	for _, lane := range []string{PolicyWindowEmergency, PolicyCold} {
		if got := selectItems(Config{}, s, lane, 10000, items, Budget{}, nil); got.Rejected || len(got.Picked) != 1 {
			t.Fatalf("rescue blocked: %+v", got)
		}
	}
}

func testPrefixStamp(b []byte, end int, changes []Replacement) PrefixStamp {
	s, _ := matchPrefixes(b, end, changes, &PrefixHistory{})
	return s
}

func TestMeasuredPrefixCannotSkipChangedIntermediateRequest(t *testing.T) {
	s := &Session{CacheState: CacheHot, LastContext: 110000, LastCacheRead: 100000}
	for i, raw := range []string{
		`{"input":["one"]}`, `{"input":["two","unrelated"]}`,
		`{"input":["one","something else","opaque"]}`,
	} {
		b := []byte(raw)
		p := &rebuildProfile{body: b, blocks: []Block{{Span: Span{Start: 10, End: 15}, NonText: true}}}
		stamp := p.bindPrefixes(b, bytes.IndexByte(b, ']'), nil, nil, s)
		if i == 2 && len(p.matched) != 0 {
			t.Fatal("charged an unrelated latest cache sample against an older branch")
		}
		s.Prefixes.Observe(stamp, 100000)
	}
}
