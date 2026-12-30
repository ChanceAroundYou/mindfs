package usecase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestAppendImportedExchangeHonorsCancellationBeforeWriting(t *testing.T) {
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	created, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Name: "cancel"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	added, err := appendImportedExchange(ctx, manager, created, "claude", agenttypes.ImportedExchange{
		Role: "agent", Content: "not written", NativeID: "cancelled-id",
	})
	if !errors.Is(err, context.Canceled) || added {
		t.Fatalf("appendImportedExchange = (%v, %v), want (false, context.Canceled)", added, err)
	}
	after, err := manager.Get(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Exchanges) != 0 {
		t.Fatalf("cancelled append wrote %d exchanges", len(after.Exchanges))
	}
}

func TestPersistImportedExchangeGroupPreservesExchangeAndAuxOrder(t *testing.T) {
	ctx := context.Background()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	created, err := manager.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "group"})
	if err != nil {
		t.Fatal(err)
	}
	exchanges := []agenttypes.ImportedExchange{
		{Role: "agent", Content: "思考开头\n思考结尾", Aux: []agenttypes.ImportedExchangeAux{{Line: 1, Thought: "中间思考"}}},
		{Role: "agent", Content: "正文第一段\n正文第二段", Aux: []agenttypes.ImportedExchangeAux{{Line: 1, Thought: "正文前思考"}}},
	}
	if err := persistImportedExchangeGroup(ctx, manager, created.Key, 7, "turn-group", exchanges); err != nil {
		t.Fatal(err)
	}
	blocks, err := manager.ReadResolvedBlocks(ctx, created.Key)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ kind, text string }{
		{"text", "思考开头"}, {"reasoning", "中间思考"}, {"text", "思考结尾"},
		{"text", "正文第一段"}, {"reasoning", "正文前思考"}, {"text", "正文第二段"},
	}
	if len(blocks) != len(want) {
		t.Fatalf("blocks = %#v, want %d ordered blocks", blocks, len(want))
	}
	for i, block := range blocks {
		kind, text := string(block.Type), block.Text
		if block.Seq != 7 || block.Pos != i || kind != want[i].kind || text != want[i].text {
			t.Errorf("block[%d] = (seq=%d pos=%d kind=%s text=%q), want (7 %d %s %q)", i, block.Seq, block.Pos, kind, text, i, want[i].kind, want[i].text)
		}
	}
	aux, err := manager.GetExchangeAux(ctx, created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(aux[7]); got != 2 || aux[7][0].Line != 1 || aux[7][1].Line != 3 {
		t.Fatalf("aux seq 7 = %#v, want global source lines 1 and 3", aux[7])
	}
}

func TestPersistImportedExchangeGroupCancellationAndBlockFailure(t *testing.T) {
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", t.TempDir()))
	created, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Name: "group-errors"})
	if err != nil {
		t.Fatal(err)
	}
	exchanges := []agenttypes.ImportedExchange{{Role: "agent", Content: "body", Aux: []agenttypes.ImportedExchangeAux{{Line: 0, Thought: "thought"}}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := persistImportedExchangeGroup(ctx, manager, created.Key, 3, "turn", exchanges); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled group error = %v, want context.Canceled", err)
	}
	if err := os.Mkdir(filepath.Join(manager.MetaDir(), "sessions", created.Key+".blocks.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := persistImportedExchangeGroup(context.Background(), manager, created.Key, 3, "turn", exchanges); err == nil {
		t.Fatal("block append to directory unexpectedly succeeded")
	}
	aux, err := manager.GetExchangeAux(context.Background(), created.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(aux) != 0 {
		t.Fatalf("aux written after block failure: %#v", aux)
	}
}
