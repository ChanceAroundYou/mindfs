package controlsync

import (
	"errors"
	"testing"
)

// Project Router 1b 控制端负责人索引（G-WTQ）。负责人和工作上下文索引复用
// ProjectRef/VerifyRef 核对映射；映射与负责人索引都不是访问许可，过期引用或
// 未关联根不能写入索引。
func TestLCProjectOwnerIndex(t *testing.T) {
	dir := t.TempDir()
	m := newTestProjectMap(t, dir)
	rebuilt := mustRegisterProject(t, m, RootObservation{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-1", Name: "mindfs"})
	other := mustRegisterProject(t, m, RootObservation{NodeID: "node-b", RootID: "mindfs", RootInstance: "ri-2", Name: "mindfs"})
	idx, err := NewProjectOwnerIndexAt(dir)
	if err != nil {
		t.Fatalf("NewProjectOwnerIndexAt: %v", err)
	}
	owner, err := idx.AssignOwner(m, rebuilt, "router-1")
	if err != nil {
		t.Fatalf("AssignOwner: %v", err)
	}
	if owner.OwnerID != "router-1" || owner.ProjectID != rebuilt.ProjectID ||
		owner.NodeID != "node-a" || owner.RootID != "mindfs" || owner.RootInstance != "ri-1" || owner.Revision != rebuilt.Revision {
		t.Fatalf("负责人应保留项目引用与节点/根: %+v", owner)
	}
	// 同名异节点是不同项目，各自负责人不串。
	if _, err := idx.AssignOwner(m, other, "router-2"); err != nil {
		t.Fatalf("AssignOwner other: %v", err)
	}
	gotA, ok, err := idx.Owner(rebuilt.ProjectID)
	if err != nil || !ok || gotA.OwnerID != "router-1" {
		t.Fatalf("Owner A = %+v ok=%v err=%v", gotA, ok, err)
	}
	gotB, ok, err := idx.Owner(other.ProjectID)
	if err != nil || !ok || gotB.OwnerID != "router-2" {
		t.Fatalf("Owner B = %+v ok=%v err=%v", gotB, ok, err)
	}

	// 工作上下文索引：同一项目可挂多个上下文，都归同一负责人。
	ctxMain, err := idx.BindWorkContext(m, rebuilt, "project-main")
	if err != nil {
		t.Fatalf("BindWorkContext main: %v", err)
	}
	ctxTask, err := idx.BindWorkContext(m, rebuilt, "task-task-1")
	if err != nil {
		t.Fatalf("BindWorkContext task: %v", err)
	}
	if ctxMain.OwnerID != "router-1" || ctxTask.OwnerID != "router-1" || ctxMain.ContextKey == ctxTask.ContextKey {
		t.Fatalf("工作上下文索引不正确: main=%+v task=%+v", ctxMain, ctxTask)
	}
	contexts, err := idx.Contexts(rebuilt.ProjectID)
	if err != nil || len(contexts) != 2 {
		t.Fatalf("Contexts = %+v err=%v, want 2", contexts, err)
	}
	resolved, ok, err := idx.ResolveContext(rebuilt.ProjectID, "task-task-1")
	if err != nil || !ok || resolved.OwnerID != "router-1" || resolved.NodeID != "node-a" {
		t.Fatalf("ResolveContext = %+v ok=%v err=%v", resolved, ok, err)
	}

	// 过期引用（根重建/解绑后旧版本）必须拒绝，且不污染索引。
	stale := rebuilt
	stale.Revision++
	if _, err := idx.AssignOwner(m, stale, "router-9"); !errors.Is(err, ErrProjectRefStale) {
		t.Fatalf("过期引用应被拒, got %v", err)
	}
	if _, err := idx.BindWorkContext(m, stale, "stale-context"); !errors.Is(err, ErrProjectRefStale) {
		t.Fatalf("过期引用上下文应被拒, got %v", err)
	}
	if got, ok, _ := idx.Owner(rebuilt.ProjectID); !ok || got.OwnerID != "router-1" {
		t.Fatalf("拒绝后负责人不应被改写: %+v", got)
	}
	// 根重建换新项目，旧项目负责人不跟到新项目。
	newRef := mustRegisterProject(t, m, RootObservation{NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-3", Name: "mindfs"})
	if _, ok, _ := idx.Owner(newRef.ProjectID); ok {
		t.Fatal("根重建后的新项目不应继承旧负责人")
	}

	// 重新打开索引文件后内容仍在。
	reopened, err := NewProjectOwnerIndexAt(dir)
	if err != nil {
		t.Fatalf("reopen index: %v", err)
	}
	if got, ok, err := reopened.Owner(rebuilt.ProjectID); err != nil || !ok || got.OwnerID != "router-1" {
		t.Fatalf("reopened Owner = %+v ok=%v err=%v", got, ok, err)
	}
	if contexts, err := reopened.Contexts(rebuilt.ProjectID); err != nil || len(contexts) != 2 {
		t.Fatalf("reopened Contexts = %+v err=%v", contexts, err)
	}
}
