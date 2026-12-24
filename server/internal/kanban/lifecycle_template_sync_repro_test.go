package kanban

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLCTemplateSyncRerunByteGrowthRepro 复现迁移重跑时工作流副本体积变化：
// 同一份来源、同一条记录，第二轮迁移只因时间戳精度与 revision 自增就重写了
// canonical 条目和草稿，字节数随之变化。重复迁移应当零增量。
func TestLCTemplateSyncRerunByteGrowthRepro(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	graph := wfDef(wfNode("a", NodeKindAgent))
	meta := defaultWorkflowMeta("wf-repro")
	meta.Name = "复现"
	version := WorkflowVersion{
		Version: "wf-repro:v1", WorkflowID: "wf-repro", Revision: "r1",
		Graph: graph, Author: "legacy", PublishedBy: "legacy",
		PublishedAt: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
	}
	draft := WorkflowDraft{
		WorkflowID: "wf-repro", Revision: "r2", Graph: graph,
		Author: "legacy", UpdatedAt: version.PublishedAt,
	}

	run := func(now time.Time) []byte {
		t.Helper()
		store := NewWorkflowStoreFile(dir, "workflows.repro.json")
		store.now = func() time.Time { return now }
		if err := store.ApplyMetaForSync(*meta); err != nil {
			t.Fatalf("ApplyMetaForSync: %v", err)
		}
		if err := store.ApplyVersionForSync(version); err != nil {
			t.Fatalf("ApplyVersionForSync: %v", err)
		}
		if err := store.ApplyDraftForSync(draft); err != nil {
			t.Fatalf("ApplyDraftForSync: %v", err)
		}
		if _, err := syncCanonicalWorkflow(ctx, store, "wf-repro", meta.Name, "legacy-migration", graph, nil, meta); err != nil {
			t.Fatalf("syncCanonicalWorkflow: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "workflows.repro.json"))
		if err != nil {
			t.Fatalf("read store: %v", err)
		}
		return raw
	}

	first := run(time.Date(2026, 12, 20, 12, 0, 0, 100_000_000, time.UTC))
	var before workflowFile
	if err := json.Unmarshal(first, &before); err != nil {
		t.Fatalf("decode first: %v", err)
	}
	second := run(time.Date(2026, 12, 20, 12, 0, 0, 123_456_789, time.UTC))
	if len(second) != len(first) {
		t.Fatalf("重跑后工作流副本体积变化：%d -> %d 字节；第二轮时间戳精度/修订自增导致重写", len(first), len(second))
	}
	if string(second) != string(first) {
		t.Fatalf("重跑后工作流副本内容变化（即使体积相同也说明重写了 revision/更新时间）")
	}
	var after workflowFile
	if err := json.Unmarshal(second, &after); err != nil {
		t.Fatalf("decode second: %v", err)
	}
	if before.Workflows["wf-repro"].Revision != after.Workflows["wf-repro"].Revision ||
		!before.Workflows["wf-repro"].UpdatedAt.Equal(after.Workflows["wf-repro"].UpdatedAt) {
		t.Fatalf("canonical 条目被重写：revision %s -> %s, updated_at %s -> %s",
			before.Workflows["wf-repro"].Revision, after.Workflows["wf-repro"].Revision,
			before.Workflows["wf-repro"].UpdatedAt, after.Workflows["wf-repro"].UpdatedAt)
	}
}
