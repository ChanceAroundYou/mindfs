package api

import (
	"context"
	"path/filepath"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func TestRouterTranscriptReaderReplaysOnlyResolvedCompletedToolCalls(t *testing.T) {
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := mkdirAllForSessionNaming(projectPath); err != nil {
		t.Fatal(err)
	}
	root, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry, roots: map[string]*RootContext{root.ID: {Root: root}}}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Name: "Replay"})
	if err != nil {
		t.Fatal(err)
	}
	call := &agenttypes.ToolCall{CallID: "call-good", Title: "edit file", Status: "complete", Kind: agenttypes.ToolKindEdit, Locations: []agenttypes.ToolCallLocation{{Path: "src/a.go"}}}
	blocks := []session.Block{
		{Seq: 1, Pos: 1, Revision: 0, Type: session.BlockTypeToolCall, ToolCall: &agenttypes.ToolCall{CallID: "call-good", Title: "edit file", Status: "interrupted", Kind: agenttypes.ToolKindEdit, Locations: []agenttypes.ToolCallLocation{{Path: "src/stale.go"}}}, MindFSID: "turn-good"},
		{Seq: 1, Pos: 1, Revision: 1, Type: session.BlockTypeToolCall, ToolCall: call, MindFSID: "turn-good"},
		{Seq: 2, Pos: 1, Revision: 0, Type: session.BlockTypeToolCall, ToolCall: &agenttypes.ToolCall{CallID: "call-pending", Status: "running", Kind: agenttypes.ToolKindEdit}, MindFSID: "turn-good"},
		{Seq: 3, Pos: 1, Revision: 0, Step: -1, Type: session.BlockTypeToolCall, ToolCall: &agenttypes.ToolCall{CallID: "call-provisional", Status: "complete", Kind: agenttypes.ToolKindEdit}, MindFSID: "turn-good"},
		{Seq: 4, Pos: 1, Revision: 0, Type: session.BlockTypeToolCall, ToolCall: &agenttypes.ToolCall{CallID: "call-read", Status: "complete", Kind: agenttypes.ToolKindRead}, MindFSID: "turn-good"},
	}
	if err := manager.AppendBlocks(context.Background(), created.Key, blocks); err != nil {
		t.Fatal(err)
	}
	reader := routerTranscriptReader{app: app}
	got, err := reader.ReadCompletedToolCalls(context.Background(), root.ID, created.Key)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("resolved calls=%+v", got)
	}
	if got[0].CallID != "call-good" || got[0].TurnID != "turn-good" || got[0].Kind != string(agenttypes.ToolKindEdit) || len(got[0].Paths) != 1 || got[0].Paths[0] != "src/a.go" {
		t.Fatalf("completed edit=%+v", got[0])
	}
	if got[1].CallID != "call-read" || got[1].Kind != string(agenttypes.ToolKindRead) || len(got[1].Paths) != 0 {
		t.Fatalf("completed read=%+v", got[1])
	}
	var _ kanban.RouterToolCallReplayReader = reader
}
