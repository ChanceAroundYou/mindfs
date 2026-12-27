package fold

import (
	"strings"
	"testing"
)

type countingTextAdapter struct {
	*fakeAdapter
	decodes int
}

func (a *countingTextAdapter) Text(body []byte, r Result) (string, bool) {
	a.decodes++
	return a.fakeAdapter.Text(body, r)
}

func TestStickyRenderNeedsNoSecondProbe(t *testing.T) {
	a := &countingTextAdapter{fakeAdapter: &fakeAdapter{blocks: true}}
	e := newTestEngine(t, a)
	e.cache = nil
	body := []byte(`{"items":["` + strings.Repeat("x", 40000) + `"]}`)
	req := Request{Body: body, Session: newTestSession(), FoldAllowed: true}
	first, err := e.Fold(req)
	if err != nil || first.NewBlocks != 1 {
		t.Fatalf("setup %v %+v", err, first)
	}
	a.decodes = 0
	second, err := e.Fold(req)
	if first.HistoryID == 0 || first.HistoryID != second.HistoryID {
		t.Fatal("new fold and sticky reuse produced different identities")
	}
	if err != nil || second.StickyBlocks != 1 || string(first.Body) != string(second.Body) || a.decodes != 1 || second.ForwardEstimate != EstimateByteTokens(second.Body) {
		t.Fatalf("decodes=%d estimate=%d err=%v", a.decodes, second.ForwardEstimate, err)
	}
}
