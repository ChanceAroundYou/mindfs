package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func tombstoneCatalog(ids ...string) WorkflowRemoteCatalog {
	out := WorkflowRemoteCatalog{}
	for _, id := range ids {
		out.Deleted = append(out.Deleted, WorkflowTombstone{ID: id, LatestVersion: id + ":v1"})
	}
	return out
}

func seedSyncedWorkflow(t *testing.T, store *WorkflowStore, id string) {
	t.Helper()
	if err := store.ApplyMetaForSync(WorkflowMeta{ID: id, Name: id, AutoSelectEnabled: true}); err != nil {
		t.Fatalf("seed meta %s: %v", id, err)
	}
	if err := store.ApplyVersionForSync(WorkflowVersion{
		Version:    id + ":v1",
		WorkflowID: id,
		Revision:   "node-r1",
		Graph:      wfDef(wfNode("a", NodeKindAgent)),
		Author:     "node:wsl-1",
	}); err != nil {
		t.Fatalf("seed version %s: %v", id, err)
	}
}

// 主控删除 → worker 拉取 → 镜像删除：版本不再解析、auto-select 不再列出。
func TestWorkflowRemotePullerRemovesTombstonedFromMirror(t *testing.T) {
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	seedSyncedWorkflow(t, mirror, "wf-gone")
	src := &fakeWorkflowRemote{catalog: tombstoneCatalog("wf-gone")}
	puller := NewWorkflowRemotePuller(src, mirror, nil, time.Minute)

	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("EnsureCatalog: %v", err)
	}
	if _, err := mirror.GetVersion(context.Background(), "wf-gone:v1"); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("mirror version err = %v, want ErrVersionNotFound", err)
	}
	if _, err := mirror.GetMeta(context.Background(), "wf-gone"); !errors.Is(err, ErrWorkflowMetaNotFound) {
		t.Fatalf("mirror meta err = %v, want ErrWorkflowMetaNotFound", err)
	}
	available, err := mirror.ListAvailable(context.Background())
	if err != nil {
		t.Fatalf("ListAvailable: %v", err)
	}
	for _, m := range available {
		if m.ID == "wf-gone" {
			t.Fatalf("tombstoned workflow still listed: %+v", m)
		}
	}
}

// 旧的 workflows.json 缓存（手工拷贝的存量）同样要清掉残留。
func TestWorkflowRemotePullerPurgesLegacyCache(t *testing.T) {
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	legacy := NewWorkflowStoreFile(t.TempDir(), "workflows.json")
	seedSyncedWorkflow(t, legacy, "wf-gone")
	src := &fakeWorkflowRemote{catalog: tombstoneCatalog("wf-gone")}
	puller := NewWorkflowRemotePuller(src, mirror, legacy, time.Minute)

	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("EnsureCatalog: %v", err)
	}
	if _, err := legacy.GetVersion(context.Background(), "wf-gone:v1"); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("legacy version err = %v, want ErrVersionNotFound", err)
	}
	if available, _ := legacy.ListAvailable(context.Background()); len(available) != 0 {
		t.Fatalf("legacy cache still lists tombstones: %+v", available)
	}
}

// 删除后又重新发布（目录同时带墓碑与新版本）：同一轮拉取里墓碑先清、新版本后落，
// 结果必须是存在而不是被误删。
func TestWorkflowRemotePullerKeepsRepublishedWorkflow(t *testing.T) {
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	seedSyncedWorkflow(t, mirror, "wf-reborn")
	catalog := tombstoneCatalog("wf-reborn")
	catalog.Metas = []WorkflowMeta{{ID: "wf-reborn", Name: "重生", AutoSelectEnabled: true}}
	catalog.Versions = []WorkflowVersion{{
		Version:    "wf-reborn:v2",
		WorkflowID: "wf-reborn",
		Revision:   "node-r2",
		Graph:      wfDef(wfNode("b", NodeKindAgent)),
		Author:     "node:wsl-1",
	}}
	src := &fakeWorkflowRemote{catalog: catalog}
	puller := NewWorkflowRemotePuller(src, mirror, nil, time.Minute)

	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("EnsureCatalog: %v", err)
	}
	if _, err := mirror.GetVersion(context.Background(), "wf-reborn:v2"); err != nil {
		t.Fatalf("republished version missing: %v", err)
	}
	if _, err := mirror.GetMeta(context.Background(), "wf-reborn"); err != nil {
		t.Fatalf("republished meta missing: %v", err)
	}
}

// 镜像里已有比墓碑更新的版本（手工导入的副本）：墓碑不得误删它。
func TestWorkflowRemotePullerKeepsNewerThanTombstone(t *testing.T) {
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	seedSyncedWorkflow(t, mirror, "wf-newer") // v1
	if err := mirror.ApplyVersionForSync(WorkflowVersion{
		Version:    "wf-newer:v2",
		WorkflowID: "wf-newer",
		Revision:   "node-r2",
		Graph:      wfDef(wfNode("b", NodeKindAgent)),
		Author:     "node:wsl-1",
	}); err != nil {
		t.Fatalf("seed v2: %v", err)
	}
	src := &fakeWorkflowRemote{catalog: tombstoneCatalog("wf-newer")} // latest_version = :v1
	puller := NewWorkflowRemotePuller(src, mirror, nil, time.Minute)

	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("EnsureCatalog: %v", err)
	}
	if _, err := mirror.GetVersion(context.Background(), "wf-newer:v2"); err != nil {
		t.Fatalf("mirror lost version newer than tombstone: %v", err)
	}
}

// 完整链路：主控删除 → worker 拉取 → specified 解析失败、auto-select 不列出。
func TestTombstonePullHidesWorkflowFromResolution(t *testing.T) {
	svc, src, _, _ := newPullThroughActivity(t)
	ctx := context.Background()
	id := "wf-remote"
	if v, err := svc.resolveWorkflowVersion(ctx, "跑远端流程", CommentWorkflowChoiceSpecified, &id); err != nil {
		t.Fatalf("seed resolve: %v", err)
	} else if v.Version != "wf-remote:v1" {
		t.Fatalf("seed version = %q", v.Version)
	}

	// 主控删除工作流：目录变成只带墓碑。
	src.catalog = tombstoneCatalog("wf-remote")
	if err := svc.workflowRemote.EnsureCatalog(ctx, true); err != nil {
		t.Fatalf("force pull: %v", err)
	}
	if _, err := svc.resolveWorkflowVersion(ctx, "再跑", CommentWorkflowChoiceSpecified, &id); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("specified after delete err = %v, want ErrVersionNotFound", err)
	}
	if _, err := svc.resolveWorkflowVersion(ctx, "随便", CommentWorkflowChoiceEmpty, nil); !errors.Is(err, ErrNoAvailableWorkflows) {
		t.Fatalf("auto-select after delete err = %v, want ErrNoAvailableWorkflows", err)
	}
}

// 拉取不能无条件重写库文件：墓碑已经在库里清干净、meta/version 无变化时，
// 每次 60 秒拉取都不该产生一次「全量读 + 全量重写」。否则删除历史越长，
// worker 每次拉取的磁盘代价越大（评审 Important）。
func TestWorkflowRemotePullerSkipsRewriteWhenNothingChanges(t *testing.T) {
	dir := t.TempDir()
	mirror := NewWorkflowStoreFile(dir, "workflows.mirror.json")
	seedSyncedWorkflow(t, mirror, "wf-live")
	path := filepath.Join(dir, "workflows.mirror.json")

	catalog := remoteCatalog()
	catalog.Deleted = tombstoneCatalog("wf-long-gone").Deleted // 库里根本没有的旧墓碑
	src := &fakeWorkflowRemote{catalog: catalog}
	puller := NewWorkflowRemotePuller(src, mirror, nil, time.Minute)
	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("first pull: %v", err)
	}

	old := time.Unix(1_600_000_000, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if err := puller.EnsureCatalog(context.Background(), true); err != nil {
		t.Fatalf("second pull: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !info.ModTime().Equal(old) {
		t.Fatalf("mirror rewritten although nothing changed: mtime %v != %v", info.ModTime(), old)
	}
}

// 墓碑永久保留：一次拉取应对每个库只做一次批量清理，而不是每个墓碑各来一遍
// 读+写。PruneForSync 在同一把锁里处理整批 id。
func TestPruneForSyncBatchesAndKeepsNewer(t *testing.T) {
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	for _, id := range []string{"wf-a", "wf-b", "wf-newer"} {
		seedSyncedWorkflow(t, mirror, id) // 各 v1
	}
	if err := mirror.ApplyVersionForSync(WorkflowVersion{
		Version:    "wf-newer:v2",
		WorkflowID: "wf-newer",
		Revision:   "node-r2",
		Graph:      wfDef(wfNode("b", NodeKindAgent)),
		Author:     "node:wsl-1",
	}); err != nil {
		t.Fatalf("seed newer v2: %v", err)
	}
	if err := mirror.PruneForSync(
		[]string{"wf-a", "wf-b", "wf-newer", "wf-absent"},
		map[string]string{"wf-a": "wf-a:v1", "wf-b": "wf-b:v1", "wf-newer": "wf-newer:v1"},
	); err != nil {
		t.Fatalf("PruneForSync: %v", err)
	}
	for _, id := range []string{"wf-a", "wf-b"} {
		if _, err := mirror.GetVersion(context.Background(), id+":v1"); !errors.Is(err, ErrVersionNotFound) {
			t.Fatalf("%s not pruned: %v", id, err)
		}
	}
	if _, err := mirror.GetVersion(context.Background(), "wf-newer:v2"); err != nil {
		t.Fatalf("newer-than-tombstone version lost: %v", err)
	}
	// 不存在的 id 不产生写：mtime 不变。
}
