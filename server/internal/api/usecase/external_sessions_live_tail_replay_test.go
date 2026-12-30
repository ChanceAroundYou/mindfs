package usecase

import (
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

type replayTailImporter struct{ *syncDeltaTestImporter }

func (*replayTailImporter) HasTranscriptTimestamps() bool { return false }

func TestInterruptedTailFullReplay(t *testing.T) {
	for _, tc := range []struct{ name, id, body, want string }{
		{"matched", "turn-u4", "最新正文", "最新正文"},
		{"unrelated", "another", "别轮正文", ""},
		{"missing identity", "", "无法归属", ""},
		{"thought only", "turn-u4", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, manager := newLiveTailTestManager(t)
			current, stamp := seedInterruptedLiveTurn(t, manager)
			importer := &replayTailImporter{&syncDeltaTestImporter{}}
			for range 94 {
				importer.exchanges = append(importer.exchanges,
					agenttypes.ImportedExchange{Role: "user", Content: "旧问题"},
					agenttypes.ImportedExchange{Role: "agent", Aux: []agenttypes.ImportedExchangeAux{{Thought: "历史片段"}}, Timestamp: stamp})
			}
			importer.exchanges = append(importer.exchanges,
				agenttypes.ImportedExchange{Role: "user", NativeID: tc.id, Content: "当前问题"},
				agenttypes.ImportedExchange{Role: "agent", Aux: []agenttypes.ImportedExchangeAux{{Thought: "当轮片段"}}, Content: tc.body, Timestamp: stamp})
			svc := &Service{Registry: &syncDeltaTestRegistry{root: *root, manager: manager, importer: importer}}
			runLiveTailSync(t, svc, root.ID, current.Key)
			got, err := manager.Get(t.Context(), current.Key, 0)
			if err != nil {
				t.Fatal(err)
			}
			blocks := blocksForSeq(t, manager, current.Key, 2)
			if len(got.Exchanges) != 2 || blocksText(blocks) != tc.want || (tc.want == "" && len(blocks) != 0) {
				t.Fatalf("rows=%d blocks=%d body=%q, want 2 rows and %q", len(got.Exchanges), len(blocks), blocksText(blocks), tc.want)
			}
		})
	}
}
