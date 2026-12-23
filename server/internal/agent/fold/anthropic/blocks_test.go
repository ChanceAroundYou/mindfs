package anthropic

import (
	"testing"
)

func TestScanPublishesMessageBlockDistribution(t *testing.T) {
	body := []byte(`{"model":"claude","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"hello"},{"type":"image","source":{"type":"base64","data":"AAAA"}}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/repo/a.go"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"result text"},{"type":"image","source":{"type":"base64","data":"BBBB"}}]}]}` +
		`]}`)
	conv, err := Adapter{}.Scan(body)
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{false, true, false, true}
	if len(conv.Blocks) != len(want) {
		t.Fatalf("blocks = %+v", conv.Blocks)
	}
	for i, block := range conv.Blocks {
		if block.NonText != want[i] || !block.Span.Valid() || block.Span.End > len(body) {
			t.Fatalf("block %d = %+v want nonText=%v", i, block, want[i])
		}
	}
}
