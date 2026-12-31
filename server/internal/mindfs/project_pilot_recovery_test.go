package mindfs

import (
	"errors"
	"testing"
	"time"
)

func TestLCProjectPilotRecovery(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	gen := lcControlToProject(t, f, lcCutoverTaskID)
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "operator", time.Hour); err != nil {
		t.Fatal(err)
	}
	fresh := NewService(testRoots{root: f.e.root})
	fresh.stores = map[string]*TaskStore{f.root: f.e.store}
	pre, err := fresh.ProjectPilotPreflight(f.ctx, f.root, lcCutoverTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if !pre.ExplicitPilot || !pre.Pilot.Eligible || !fresh.ProjectPilotOccupied(f.root) || !pre.ActionAuthorizationRequired {
		t.Fatalf("new service lost registration: %+v", pre)
	}
	old := f.svc.projectDialogActionPilot(f.root)
	if _, err = f.e.store.db.Exec(`UPDATE project_pilot_registration SET expires_ns=? WHERE root_id=?`, time.Now().Add(-time.Minute).UnixNano(), f.root); err != nil {
		t.Fatal(err)
	}
	pre, err = fresh.ProjectPilotPreflight(f.ctx, f.root, lcCutoverTaskID)
	if err != nil || !pre.ExplicitPilot || pre.Pilot.Eligible || !fresh.ProjectPilotOccupied(f.root) {
		t.Fatalf("expiry: %+v %v", pre, err)
	}
	if _, err = fresh.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "intruder", time.Hour); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatalf("different actor renewed: %v", err)
	}
	if _, err = fresh.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen-1, "operator", time.Hour); !errors.Is(err, ErrProjectCutoverGenerationConflict) {
		t.Fatalf("old generation renewed: %v", err)
	}
	if _, err = fresh.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "operator", time.Hour); err != nil {
		t.Fatalf("explicit renewal: %v", err)
	}
	if f.svc.projectDialogActionPilot(f.root) == old {
		t.Fatal("old pilot reference survived renewal")
	}
	if _, err = fresh.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "operator", time.Hour); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatalf("replayed registration: %v", err)
	}
	if _, err = fresh.ProjectPilotRevoke(f.ctx, f.root, lcCutoverTaskID, gen); err != nil {
		t.Fatal(err)
	}
	if f.svc.ProjectPilotOccupied(f.root) || fresh.ProjectPilotOccupied(f.root) {
		t.Fatal("revocation not visible across services")
	}
	if _, err = fresh.ProjectPilotRevoke(f.ctx, f.root, lcCutoverTaskID, gen); !errors.Is(err, ErrProjectPilotControlNoPilot) {
		t.Fatalf("replayed revoke: %v", err)
	}
	if _, err = fresh.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "operator", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.store.db.Exec(`UPDATE tasks SET archived_at=? WHERE root_id=? AND id=?`, time.Now().UTC().Format(time.RFC3339), f.root, lcCutoverTaskID); err != nil {
		t.Fatal(err)
	}
	pre, err = fresh.ProjectPilotPreflight(f.ctx, f.root, lcCutoverTaskID)
	if err != nil || pre.Pilot.Eligible {
		t.Fatalf("archived pilot eligible: %+v %v", pre, err)
	}
}

// 同设备两个根共享物理库。未指定根的旧内存接口不得报告已清除持久登记。
func TestLCProjectPilotRecoverySharedDevice(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	gen := lcControlToProject(t, f, lcCutoverTaskID)
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "operator", time.Hour); err != nil {
		t.Fatal(err)
	}
	p := f.svc.projectDialogActionPilot(f.root)
	other := *p
	other.RootID = "another"
	other.ProjectID = "another-project"
	other.TaskID = "another-task"
	if _, err := f.e.store.CreateTask(f.ctx, Task{ID: other.TaskID, RootID: other.RootID, Status: StatusPending}, TaskEvent{ID: "create-other", TaskID: other.TaskID, Type: "created"}); err != nil {
		t.Fatal(err)
	}
	if err := registerPilot(f.ctx, f.e.store, &other); err != nil {
		t.Fatal(err)
	}
	fresh := NewService(testRoots{root: f.e.root})
	otherRoot := f.e.root
	otherRoot.ID = other.RootID
	fresh.stores = map[string]*TaskStore{f.root: f.e.store, other.RootID: {root: otherRoot, scopeSource: historicalScopes{}, db: f.e.store.db, now: time.Now}}
	a, b := fresh.projectDialogActionPilot(f.root), fresh.projectDialogActionPilot(other.RootID)
	if a == nil || b == nil || *a != *p || *b != other {
		t.Fatalf("after restart: %+v %+v", a, b)
	}
	if err := fresh.SetProjectDialogActionPilot(nil); !errors.Is(err, ErrProjectPilotControlPilotConflict) {
		t.Fatalf("unscoped revoke claimed success: %v", err)
	}
	if _, err := fresh.ProjectPilotRevoke(f.ctx, f.root, lcCutoverTaskID, gen); err != nil {
		t.Fatal(err)
	}
	if f.svc.ProjectPilotOccupied(f.root) || fresh.projectDialogActionPilot(other.RootID) != b {
		t.Fatal("targeted revocation crossed roots or was not durable")
	}
}

// 真正关闭并重开数据库。任务归档释放当前登记，取消归档不能恢复旧的提议资格。
func TestLCProjectPilotRecoveryArchive(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	gen := lcControlToProject(t, f, lcCutoverTaskID)
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, lcCutoverTaskID, gen, "operator", time.Hour); err != nil {
		t.Fatal(err)
	}
	f.rs.Close()
	f.rs = nil
	f.e.reopen()
	f.svc = NewService(testRoots{root: f.e.root})
	f.svc.stores = map[string]*TaskStore{f.root: f.e.store}
	if p := f.svc.ProjectDialogActionPilotStatus(f.ctx, f.main); !p.Eligible || p.TaskID != lcCutoverTaskID {
		t.Fatalf("lost after reopening database: %+v", p)
	}
	archive := ArchiveTaskInput{RootID: f.root, TaskID: lcCutoverTaskID, Archived: true}
	if _, err := f.svc.ArchiveTask(f.ctx, archive); !errors.Is(err, ErrTaskNotArchivable) || !f.svc.ProjectPilotOccupied(f.root) {
		t.Fatalf("rejected archive: %v", err)
	}
	if err := f.e.store.UpdateTaskStatus(f.ctx, lcCutoverTaskID, StatusSuccess, true); err != nil {
		t.Fatal(err)
	}
	if !f.svc.ProjectPilotOccupied(f.root) {
		t.Fatal("completion must still allow archiving")
	}
	if _, err := f.svc.ArchiveTask(f.ctx, archive); err != nil {
		t.Fatal(err)
	}
	if f.svc.ProjectPilotOccupied(f.root) {
		t.Fatal("archived task still blocks next handoff")
	}
	archive.Archived = false
	if _, err := f.svc.ArchiveTask(f.ctx, archive); err != nil || f.svc.ProjectPilotOccupied(f.root) {
		t.Fatalf("unarchive restored registration: %v", err)
	}
	const next = "task_next"
	f.createTask(next)
	f.bindTask(next, 1)
	nextGen := lcControlToProject(t, f, next)
	if _, err := f.svc.ProjectPilotRegister(f.ctx, f.root, next, nextGen, "operator", time.Hour); err != nil {
		t.Fatalf("next handoff: %v", err)
	}
	archive.Archived = true
	if _, err := f.svc.ArchiveTask(f.ctx, archive); err != nil {
		t.Fatal(err)
	}
	if p := f.svc.ProjectDialogActionPilotStatus(f.ctx, f.main); !p.Eligible || p.TaskID != next {
		t.Fatalf("re-archiving old task affected new handoff: %+v", p)
	}
}
