package api

import (
	"context"
	"testing"

	"mindfs/server/internal/session"
)

func TestRunSessionPreviewFiltersPrivateBlocks(t *testing.T) {
	messages := []session.Exchange{{Seq: 1, Role: "user", LegacyContent: "question"}, {Seq: 2, Role: "agent"}, {Seq: 3, Role: "agent"}, {Seq: 4, Role: "tool", LegacyContent: "tool"}}
	blocks := map[int][]session.Block{2: {{Type: session.BlockTypeText, Text: "visible\nanswer"}}, 3: {{Type: session.BlockTypeReasoning, Text: "private"}}}
	if got := previewMessage(messages, blocks); got != "visible answer" {
		t.Fatal(got)
	}
}

func TestRunSessionPreviewReadsRecentMessage(t *testing.T) {
	h, root, manager := newSessionCreateTestHandler(t, "claude")
	ctx := context.Background()
	item, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Review"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddExchangeForAgent(ctx, item, "user", "审核结果", "claude", "", "", ""); err != nil {
		t.Fatal(err)
	}
	preview, ok := h.runSessionPreview(ctx, root, item.Key)
	if !ok || preview.Text != "审核结果" || preview.Name != "Review" || preview.Updated.IsZero() {
		t.Fatalf("preview=%+v", preview)
	}
}
