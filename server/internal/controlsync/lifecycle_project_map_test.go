package controlsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func newTestProjectMap(t *testing.T, dir string) *ProjectMap {
	t.Helper()
	m, err := NewProjectMapAt(dir)
	if err != nil {
		t.Fatalf("NewProjectMapAt: %v", err)
	}
	return m
}

func mustRegisterProject(t *testing.T, m *ProjectMap, obs RootObservation) ProjectRef {
	t.Helper()
	ref, err := m.RegisterRoot(obs)
	if err != nil {
		t.Fatalf("RegisterRoot(%s/%s): %v", obs.NodeID, obs.RootID, err)
	}
	return ref
}

func mustResolveProject(t *testing.T, m *ProjectMap, nodeID, rootID string) ProjectRef {
	t.Helper()
	ref, ok, err := m.Resolve(nodeID, rootID)
	if err != nil {
		t.Fatalf("Resolve(%s/%s): %v", nodeID, rootID, err)
	}
	if !ok {
		t.Fatalf("Resolve(%s/%s): 映射不存在", nodeID, rootID)
	}
	return ref
}

func changesToRecords(changes []RemoteChange) []Record {
	out := make([]Record, 0, len(changes))
	for _, ch := range changes {
		out = append(out, Record{
			Domain: ch.Domain, Key: ch.Key, Hash: ch.Hash, Rev: ch.Rev,
			Payload: ch.Payload, Deleted: ch.Deleted, Origin: ch.Origin, UpdatedAt: ch.UpdatedAt,
		})
	}
	return out
}

func applyProjectChanges(t *testing.T, domain *ProjectsDomain, changes []RemoteChange) {
	t.Helper()
	for _, rec := range changesToRecords(changes) {
		if err := domain.Apply(context.Background(), rec); err != nil {
			t.Fatalf("Apply(%s, deleted=%v, rev=%d): %v", rec.Key, rec.Deleted, rec.Rev, err)
		}
	}
}

func captureProjectDomain(t *testing.T, store *Store, domain *ProjectsDomain) int {
	t.Helper()
	reg, err := NewRegistry(domain)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	cap, err := NewCapturer(store, reg, "home")
	if err != nil {
		t.Fatalf("NewCapturer: %v", err)
	}
	n, err := cap.CaptureDomain(context.Background(), DomainProjects)
	if err != nil {
		t.Fatalf("CaptureDomain: %v", err)
	}
	return n
}

func TestLCProjectMap(t *testing.T) {
	ctx := context.Background()

	t.Run("同名异节点保持独立且候选不自动合并", func(t *testing.T) {
		m := newTestProjectMap(t, t.TempDir())
		a := mustRegisterProject(t, m, RootObservation{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-a", Name: "mindfs"})
		b := mustRegisterProject(t, m, RootObservation{NodeID: "node-b", RootID: "mindfs", RootInstance: "ri-b", Name: "mindfs"})
		if a.ProjectID == b.ProjectID {
			t.Fatalf("同名异节点被合并成同一项目 %q", a.ProjectID)
		}
		if a.NodeID != "node-a" || b.NodeID != "node-b" || a.RootID != "mindfs" || b.RootID != "mindfs" {
			t.Fatalf("引用丢掉了来源: a=%+v b=%+v", a, b)
		}
		cands, err := m.Candidates(RootObservation{NodeID: "node-b", RootID: "mindfs", RootInstance: "ri-b", Name: "mindfs"})
		if err != nil {
			t.Fatalf("Candidates: %v", err)
		}
		if len(cands) != 1 || cands[0].ProjectID != a.ProjectID || cands[0].NodeID != "node-a" {
			t.Fatalf("候选应只展示另一个同名根，实际 %+v", cands)
		}
		if got := mustResolveProject(t, m, "node-b", "mindfs"); got.ProjectID != b.ProjectID {
			t.Fatalf("候选展示后 node-b 被自动合并: got=%+v want=%+v", got, b)
		}
		if err := m.VerifyRef(a); err != nil {
			t.Fatalf("VerifyRef(a): %v", err)
		}
		stale := a
		stale.Revision++
		if err := m.VerifyRef(stale); !errors.Is(err, ErrProjectRefStale) {
			t.Fatalf("VerifyRef(stale) = %v, want ErrProjectRefStale", err)
		}
	})

	t.Run("根重建换新项目且旧根实例不可复用", func(t *testing.T) {
		m := newTestProjectMap(t, t.TempDir())
		first := mustRegisterProject(t, m, RootObservation{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-1", Name: "mindfs"})
		second := mustRegisterProject(t, m, RootObservation{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-2", Name: "mindfs"})
		if second.ProjectID == first.ProjectID {
			t.Fatalf("根重建复用了旧项目 %q", first.ProjectID)
		}
		if second.RootInstance != "ri-2" || second.Revision <= first.Revision {
			t.Fatalf("根重建引用不正确: first=%+v second=%+v", first, second)
		}
		if got := mustResolveProject(t, m, "node-a", "mindfs"); got != second {
			t.Fatalf("Resolve = %+v, want %+v", got, second)
		}
		if err := m.VerifyRef(first); !errors.Is(err, ErrProjectRefStale) {
			t.Fatalf("旧根引用应失效: %v", err)
		}
		_, err := m.Bind(BindRequest{NodeID: "node-b", RootID: "other", RootInstance: "ri-1", ProjectID: second.ProjectID})
		if !errors.Is(err, ErrRootInstanceReused) {
			t.Fatalf("把旧根实例挂到别的根/项目应被拒绝: %v", err)
		}
		// 同步到副本后，副本也要能拒绝复用旧根实例，而不是只靠主控内存。
		sourceStore := openTestStore(t)
		sourceDomain := NewProjectsDomain(m)
		captureProjectDomain(t, sourceStore, sourceDomain)
		changes, err := sourceStore.ListChangesSince(ctx, 0, 1000)
		if err != nil {
			t.Fatalf("ListChangesSince: %v", err)
		}
		targetMap := newTestProjectMap(t, t.TempDir())
		targetDomain := NewProjectsDomain(targetMap)
		applyProjectChanges(t, targetDomain, changes)
		badPayload, err := json.Marshal(ProjectMapping{
			NodeID: "node-b", RootID: "other", RootInstance: "ri-1", ProjectID: second.ProjectID, Revision: 1,
		})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		badRec := Record{Domain: DomainProjects, Key: projectMappingKey("node-b", "other"), Payload: badPayload}
		if badRec.Hash, err = HashRecord(badRec); err != nil {
			t.Fatalf("HashRecord: %v", err)
		}
		if err := targetDomain.Apply(ctx, badRec); !errors.Is(err, ErrRootInstanceReused) {
			t.Fatalf("副本 Apply 复用根实例 = %v, want ErrRootInstanceReused", err)
		}
	})

	t.Run("显式关联隔离不同项目", func(t *testing.T) {
		m := newTestProjectMap(t, t.TempDir())
		alpha := mustRegisterProject(t, m, RootObservation{NodeID: "node-a", RootID: "alpha", RootInstance: "ri-alpha", Name: "Alpha"})
		beta := mustRegisterProject(t, m, RootObservation{NodeID: "node-b", RootID: "beta", RootInstance: "ri-beta", Name: "Beta"})
		if alpha.ProjectID == beta.ProjectID {
			t.Fatalf("不同项目拿到了同一 id %q", alpha.ProjectID)
		}
		store := openTestStore(t)
		captureProjectDomain(t, store, NewProjectsDomain(m))
		initial, err := store.ListChangesSince(ctx, 0, 1000)
		if err != nil {
			t.Fatalf("ListChangesSince initial: %v", err)
		}
		target := newTestProjectMap(t, t.TempDir())
		targetDomain := NewProjectsDomain(target)
		applyProjectChanges(t, targetDomain, initial)
		bound, err := m.Bind(BindRequest{NodeID: "node-b", RootID: "beta", RootInstance: "ri-beta", ProjectID: alpha.ProjectID})
		if err != nil {
			t.Fatalf("Bind: %v", err)
		}
		if bound.ProjectID != alpha.ProjectID || bound.Revision <= beta.Revision {
			t.Fatalf("显式关联结果不对: bound=%+v beta=%+v", bound, beta)
		}
		if got := mustResolveProject(t, m, "node-a", "alpha"); got.ProjectID != alpha.ProjectID {
			t.Fatalf("alpha 被关联影响了: %+v", got)
		}
		if got := mustResolveProject(t, m, "node-b", "beta"); got != bound {
			t.Fatalf("beta 关联未生效: %+v", got)
		}
		if err := m.VerifyRef(beta); !errors.Is(err, ErrProjectRefStale) {
			t.Fatalf("旧引用应失效: %v", err)
		}
		if n := captureProjectDomain(t, store, NewProjectsDomain(m)); n == 0 {
			t.Fatal("显式关联应产生同步变更")
		}
		bindChanges, err := store.ListChangesSince(ctx, initial[len(initial)-1].Rev+1, 1000)
		if err != nil {
			t.Fatalf("ListChangesSince bind: %v", err)
		}
		applyProjectChanges(t, targetDomain, bindChanges)
		if got := mustResolveProject(t, target, "node-b", "beta"); got != bound {
			t.Fatalf("副本未同步显式关联: got=%+v want=%+v", got, bound)
		}
		if err := target.VerifyRef(bound); err != nil {
			t.Fatalf("副本引用核对失败: %v", err)
		}
		_, err = m.Bind(BindRequest{NodeID: "node-b", RootID: "beta", RootInstance: "ri-alpha", ProjectID: beta.ProjectID})
		if !errors.Is(err, ErrRootInstanceReused) {
			t.Fatalf("使用别的根的实例应被拒绝: %v", err)
		}
	})

	t.Run("重复导入幂等且不产生新变更", func(t *testing.T) {
		dir := t.TempDir()
		source := newTestProjectMap(t, dir)
		obs := RootObservation{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-a", Name: "mindfs"}
		first := mustRegisterProject(t, source, obs)
		store := openTestStore(t)
		domain := NewProjectsDomain(source)
		if n := captureProjectDomain(t, store, domain); n == 0 {
			t.Fatal("首次导入应写入变更")
		}
		changes, err := store.ListChangesSince(ctx, 0, 1000)
		if err != nil {
			t.Fatalf("ListChangesSince: %v", err)
		}
		if len(changes) == 0 {
			t.Fatal("Store 里没有项目变更")
		}
		again := mustRegisterProject(t, source, obs)
		if again != first {
			t.Fatalf("重复导入返回了新引用: first=%+v again=%+v", first, again)
		}
		if n := captureProjectDomain(t, store, domain); n != 0 {
			t.Fatalf("重复导入仍产生 %d 条变更", n)
		}
		snapshot, err := domain.Snapshot(ctx)
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		snapshot2, err := domain.Snapshot(ctx)
		if err != nil {
			t.Fatalf("Snapshot again: %v", err)
		}
		if !sameRecordHashes(snapshot, snapshot2) {
			t.Fatal("重复快照不稳定")
		}
		target := newTestProjectMap(t, t.TempDir())
		targetDomain := NewProjectsDomain(target)
		applyProjectChanges(t, targetDomain, changes)
		applyProjectChanges(t, targetDomain, changes)
		targetSnapshot, err := targetDomain.Snapshot(ctx)
		if err != nil {
			t.Fatalf("target Snapshot: %v", err)
		}
		if !sameRecordHashes(snapshot, targetSnapshot) {
			t.Fatalf("目标导入后与源不一致: source=%v target=%v", recordKeys(snapshot), recordKeys(targetSnapshot))
		}
		reopened := newTestProjectMap(t, dir)
		if got := mustResolveProject(t, reopened, "node-a", "mindfs"); got != first {
			t.Fatalf("重开文件后项目身份不稳定: got=%+v want=%+v", got, first)
		}
	})

	t.Run("离线解绑与迟到旧版本不复活", func(t *testing.T) {
		source := newTestProjectMap(t, t.TempDir())
		ref := mustRegisterProject(t, source, RootObservation{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-a", Name: "mindfs"})
		store := openTestStore(t)
		sourceDomain := NewProjectsDomain(source)
		captureProjectDomain(t, store, sourceDomain)
		initial, err := store.ListChangesSince(ctx, 0, 1000)
		if err != nil {
			t.Fatalf("ListChangesSince initial: %v", err)
		}
		var oldMapping Record
		foundMapping := false
		for _, rec := range changesToRecords(initial) {
			if rec.Key == projectMappingKey("node-a", "mindfs") {
				oldMapping, foundMapping = rec, true
			}
		}
		if !foundMapping {
			t.Fatalf("初始变更没有活动映射（%v）", projectChangesKeys(initial))
		}
		target := newTestProjectMap(t, t.TempDir())
		targetDomain := NewProjectsDomain(target)
		applyProjectChanges(t, targetDomain, initial)

		retired, err := source.Unbind("node-a", "mindfs")
		if err != nil {
			t.Fatalf("Unbind: %v", err)
		}
		if retired.ProjectID != ref.ProjectID || retired.Revision != ref.Revision+1 {
			t.Fatalf("解绑修订不对: ref=%+v retired=%+v", ref, retired)
		}
		if _, ok, err := source.Resolve("node-a", "mindfs"); err != nil || ok {
			t.Fatalf("解绑后仍在活动映射: ok=%v err=%v", ok, err)
		}
		maxRev := initial[len(initial)-1].Rev
		if n := captureProjectDomain(t, store, sourceDomain); n == 0 {
			t.Fatal("解绑应写入变更与删除记录")
		}
		unbindChanges, err := store.ListChangesSince(ctx, maxRev+1, 1000)
		if err != nil {
			t.Fatalf("ListChangesSince unbind: %v", err)
		}
		deletedRecordSeen := false
		for _, ch := range unbindChanges {
			if ch.Key == projectMappingKey("node-a", "mindfs") {
				if !ch.Deleted {
					t.Fatalf("解绑产生的映射记录不是墓碑: %+v", ch)
				}
				deletedRecordSeen = true
			}
		}
		if !deletedRecordSeen {
			t.Fatalf("解绑没有留下删除记录: %v", projectChangesKeys(unbindChanges))
		}
		stored, ok, err := store.GetRecord(ctx, DomainProjects, projectMappingKey("node-a", "mindfs"))
		if err != nil || !ok || !stored.Deleted {
			t.Fatalf("Store 映射记录应为墓碑: ok=%v deleted=%v err=%v", ok, stored.Deleted, err)
		}
		if len(unbindChanges) == 0 {
			t.Fatal("解绑没有产生增量记录")
		}
		cursor := unbindChanges[len(unbindChanges)-1].Rev
		applyProjectChanges(t, targetDomain, unbindChanges)
		if _, ok, err := target.Resolve("node-a", "mindfs"); err != nil || ok {
			t.Fatalf("解绑同步后副本仍活动: ok=%v err=%v", ok, err)
		}
		// 离线节点迟到的旧版本（活记录）不能把已解绑映射复活。
		if err := targetDomain.Apply(ctx, oldMapping); err != nil {
			t.Fatalf("副本 Apply 迟到旧版本: %v", err)
		}
		if _, ok, err := target.Resolve("node-a", "mindfs"); err != nil || ok {
			t.Fatalf("迟到旧版本复活了副本映射: ok=%v err=%v", ok, err)
		}
		if err := sourceDomain.Apply(ctx, oldMapping); err != nil {
			t.Fatalf("主控 Apply 迟到旧版本: %v", err)
		}
		if _, ok, err := source.Resolve("node-a", "mindfs"); err != nil || ok {
			t.Fatalf("迟到旧版本复活了主控映射: ok=%v err=%v", ok, err)
		}
		// 解绑后显式重新关联得到新版本；再回放更旧的活记录仍不得回退。
		rebound, err := source.Bind(BindRequest{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-a", ProjectID: ref.ProjectID})
		if err != nil {
			t.Fatalf("解绑后显式重新关联: %v", err)
		}
		if rebound.Revision <= retired.Revision {
			t.Fatalf("重新关联修订未推进: %+v", rebound)
		}
		if n := captureProjectDomain(t, store, sourceDomain); n == 0 {
			t.Fatal("重新关联应写入变更")
		}
		rebindChanges, err := store.ListChangesSince(ctx, cursor+1, 1000)
		if err != nil {
			t.Fatalf("ListChangesSince rebind: %v", err)
		}
		if len(rebindChanges) == 0 {
			t.Fatal("重新关联没有增量记录")
		}
		applyProjectChanges(t, targetDomain, rebindChanges)
		// 重新关联后再次回放最初的旧变更（revision/rootmap 均 rev1）。
		for _, rec := range changesToRecords(initial) {
			if rec.Key == projectMappingKey("node-a", "mindfs") || rec.Key == projectRevisionKey("node-a", "mindfs") {
				if err := targetDomain.Apply(ctx, rec); err != nil {
					t.Fatalf("副本 Apply 旧版本 %s: %v", rec.Key, err)
				}
				if err := sourceDomain.Apply(ctx, rec); err != nil {
					t.Fatalf("主控 Apply 旧版本 %s: %v", rec.Key, err)
				}
			}
		}
		if got := mustResolveProject(t, source, "node-a", "mindfs"); got != rebound {
			t.Fatalf("主控重新关联被旧版本覆盖: got=%+v want=%+v", got, rebound)
		}
		if got := mustResolveProject(t, target, "node-a", "mindfs"); got != rebound {
			t.Fatalf("副本重新关联被旧版本覆盖: got=%+v want=%+v", got, rebound)
		}
		if err := target.VerifyRef(rebound); err != nil {
			t.Fatalf("副本重新关联引用失效: %v", err)
		}
	})
}

func projectChangesKeys(changes []RemoteChange) []string {
	out := make([]string, 0, len(changes))
	for _, ch := range changes {
		out = append(out, fmt.Sprintf("%s(deleted=%v,rev=%d)", ch.Key, ch.Deleted, ch.Rev))
	}
	return out
}
