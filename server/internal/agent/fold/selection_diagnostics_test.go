package fold

import (
	"strings"
	"testing"
)

func TestSelectionRejectionsKeepMixedReasons(t *testing.T) {
	body := []byte(strings.Repeat("x", 100000))
	profile := &rebuildProfile{body: body, blocks: []Block{
		{Span: Span{Start: 96000, End: 100000}, NonText: true},
	}}
	items := []selectionItem{
		{start: 1000, width: 40000, net: 6995},
		{start: 90000, width: 5000, net: 3245},
	}
	session := &Session{LastContext: 10000, LastCacheRead: 10000}
	res := selectNetBenefit(items, len(body), session, Budget{MinNetTokens: 8192}, profile)
	if !res.Rejected || res.DelayReason != DelayBelowNetSavings {
		t.Fatalf("existing decision changed: %+v", res)
	}
	var out Outcome
	applySelection(&out, res)
	if got := out.SelectionRejections; got.BelowMinNet != 1 || got.RebuildNonTextUnknown != 1 ||
		got.Total() != 2 || out.SelectionEvaluations != 2 {
		t.Fatalf("selection rejections: %+v; evaluations=%d", got, out.SelectionEvaluations)
	}
}
