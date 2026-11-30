package kanban

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Step 契约必须随事件一起落盘并读回：step_id 是稳定身份，step_kind 是类型，
// step_seq 是顺序；旧事件三者为空值时不参与 Step 投影。
func TestRouterStoreRoundTripsStepContract(t *testing.T) {
	store := newRouterEventStore(t)
	ctx := context.Background()
	ev := baseRouterEvent(RouterEventTurnSettled, "step-contract")
	ev.StepID = "step-1"
	ev.StepKind = RouterStepKindTool
	ev.StepSeq = 3
	inserted := mustInsertRouterEvent(t, store, ev)

	events, err := store.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	got := events[0]
	if got.StepID != inserted.StepID || got.StepKind != inserted.StepKind || got.StepSeq != inserted.StepSeq {
		t.Fatalf("step contract = %q/%q/%d, want %q/%q/%d", got.StepID, got.StepKind, got.StepSeq, inserted.StepID, inserted.StepKind, inserted.StepSeq)
	}
}

// 旧库升级：没有 step 三列的历史行迁移后读到空值/0，迁移后写入仍能往返。
func TestRouterEventStoreMigratesLegacyStepDefaults(t *testing.T) {
	store := newRouterEventStore(t)
	ctx := context.Background()
	db := store.db

	var createSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'router_events'`).Scan(&createSQL); err != nil {
		t.Fatalf("read router_events schema: %v", err)
	}
	legacyDDL := make([]string, 0, strings.Count(createSQL, "\n")+1)
	for _, line := range strings.Split(createSQL, "\n") {
		if strings.Contains(line, "step_id") || strings.Contains(line, "step_kind") || strings.Contains(line, "step_seq") {
			continue
		}
		legacyDDL = append(legacyDDL, line)
	}
	if _, err := db.Exec(`DROP TABLE router_events`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := db.Exec(strings.Join(legacyDDL, "\n")); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO router_events
		(id, root_id, task_id, run_id, kind, instance_key, unique_key, turn_id, status, created_at, updated_at)
		VALUES ('revt-legacy', 'root-a', 'task-1', 'run-1', 'turn_settled', 'legacy', 'task-1\x00run-1\x00turn_settled\x00legacy', 'turn-1', 'done', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	routerEventMigrateMu.Lock()
	delete(routerEventMigrated, db)
	routerEventMigrateMu.Unlock()

	events, err := store.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask after migration: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("legacy events = %d, want 1", len(events))
	}
	if events[0].StepID != "" || events[0].StepKind != "" || events[0].StepSeq != 0 {
		t.Fatalf("legacy step defaults = %q/%q/%d, want empty/empty/0", events[0].StepID, events[0].StepKind, events[0].StepSeq)
	}

	rows, err := db.Query(`PRAGMA table_info(router_events)`)
	if err != nil {
		t.Fatalf("PRAGMA table_info: %v", err)
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt interface{}
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		found[name] = true
	}
	for _, col := range []string{"step_id", "step_kind", "step_seq"} {
		if !found[col] {
			t.Fatalf("column %q missing after migration", col)
		}
	}

	fresh := baseRouterEvent(RouterEventTurnSettled, "after-migration")
	fresh.StepID = "step-after"
	fresh.StepKind = RouterStepKindReply
	fresh.StepSeq = 7
	mustInsertRouterEvent(t, store, fresh)
	events, err = store.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask after insert: %v", err)
	}
	var after RouterEvent
	for _, ev := range events {
		if ev.StepID == "step-after" {
			after = ev
		}
	}
	if after.StepID != "step-after" || after.StepKind != RouterStepKindReply || after.StepSeq != 7 {
		t.Fatalf("fresh row step contract = %q/%q/%d, want step-after/reply/7", after.StepID, after.StepKind, after.StepSeq)
	}
}

// Step 三元组在写入时归一化并校验：StepID 去空白；三元组要么全空（旧事件），
// 要么有 StepID + 合法类型 + 非负 seq；StepSeq 不允许负数。
func TestRouterEventInsertValidatesStepContract(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		stepID  string
		kind    RouterStepKind
		seq     int
		wantErr bool
	}{
		{name: "tool with whitespace", stepID: " step-1 ", kind: RouterStepKindTool, seq: 2},
		{name: "legacy empty trio"},
		{name: "step id without kind", stepID: "step-1", wantErr: true},
		{name: "kind without step id", kind: RouterStepKindTool, wantErr: true},
		{name: "seq without step id", seq: 2, wantErr: true},
		{name: "whitespace step id with kind", stepID: "  ", kind: RouterStepKindGate, wantErr: true},
		{name: "unknown kind", stepID: "step-1", kind: "message", wantErr: true},
		{name: "negative seq", stepID: "step-1", kind: RouterStepKindTool, seq: -1, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newRouterEventStore(t)
			ev := baseRouterEvent(RouterEventTurnSettled, tc.name)
			ev.StepID, ev.StepKind, ev.StepSeq = tc.stepID, tc.kind, tc.seq
			inserted, ok, err := store.InsertEvent(ctx, ev)
			if tc.wantErr {
				if err == nil || ok {
					t.Fatalf("InsertEvent step=%q/%q/%d: inserted=%v err=%v, want rejection", tc.stepID, tc.kind, tc.seq, ok, err)
				}
				return
			}
			if err != nil || !ok {
				t.Fatalf("InsertEvent step=%q/%q/%d: inserted=%v err=%v, want accepted", tc.stepID, tc.kind, tc.seq, ok, err)
			}
			events, err := store.ListEventsByTask(ctx, "task-1")
			if err != nil || len(events) != 1 {
				t.Fatalf("ListEventsByTask: %d events, err=%v", len(events), err)
			}
			if events[0].StepID != strings.TrimSpace(tc.stepID) || events[0].StepKind != tc.kind || events[0].StepSeq != tc.seq {
				t.Fatalf("stored step = %q/%q/%d, want %q/%q/%d", events[0].StepID, events[0].StepKind, events[0].StepSeq,
					strings.TrimSpace(tc.stepID), tc.kind, tc.seq)
			}
			if inserted.StepID != strings.TrimSpace(tc.stepID) {
				t.Fatalf("inserted step id = %q, want %q", inserted.StepID, strings.TrimSpace(tc.stepID))
			}
		})
	}
}

// Step 投影按 TurnID+StepID 聚合；同一 Step 的不同事件 ID 只收一次，
// 非法/空类型与没有 StepID 的旧事件都不生成 Step。
func TestProjectRouterRunGroupsStepsByTurnAndStepID(t *testing.T) {
	stepEvent := func(id, turnID, stepID string, kind RouterStepKind, seq int) RouterEvent {
		return RouterEvent{
			ID: id, TaskID: "task-1", RunID: "run-1",
			TurnID: turnID, StepID: stepID, StepKind: kind, StepSeq: seq,
		}
	}
	events := []RouterEvent{
		stepEvent("e1", "turn-a", "step-1", RouterStepKindTool, 2),
		stepEvent("e1", "turn-a", "step-1", RouterStepKindTool, 2), // 重复事件 ID
		stepEvent("e2", "turn-a", "step-1", RouterStepKindTool, 2),
		stepEvent("e3", "turn-a", "step-2", RouterStepKindReply, 1),
		stepEvent("e4", "turn-b", "step-1", RouterStepKindGate, 1),
		stepEvent("e5", "turn-a", "legacy", "", 1),
		stepEvent("e6", "turn-a", "unknown", "message", 1),
		stepEvent("e7", "turn-a", "", RouterStepKindTool, 1),
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	got := make(map[string]RouterStep, len(projection.Steps))
	for _, step := range projection.Steps {
		key := step.TurnID + "\x00" + step.StepID
		if _, dup := got[key]; dup {
			t.Fatalf("duplicate step key %q in %+v", key, projection.Steps)
		}
		got[key] = step
	}
	want := []RouterStep{
		{StepID: "step-1", TurnID: "turn-a", Kind: RouterStepKindTool, Seq: 2, EventIDs: []string{"e1", "e2"}},
		{StepID: "step-2", TurnID: "turn-a", Kind: RouterStepKindReply, Seq: 1, EventIDs: []string{"e3"}},
		{StepID: "step-1", TurnID: "turn-b", Kind: RouterStepKindGate, Seq: 1, EventIDs: []string{"e4"}},
	}
	if len(got) != len(want) {
		t.Fatalf("steps = %+v, want %d steps", got, len(want))
	}
	for _, expected := range want {
		key := expected.TurnID + "\x00" + expected.StepID
		if !reflect.DeepEqual(got[key], expected) {
			t.Fatalf("step %q = %+v, want %+v", key, got[key], expected)
		}
	}
}

// Step 排序稳定：正数 seq 优先升序，同 seq 或无 seq 时按事件 ID/身份回退；
// 输入顺序反转不改变结果。
func TestProjectRouterRunOrdersStepsDeterministically(t *testing.T) {
	stepEvent := func(id, turnID, stepID string, kind RouterStepKind, seq int) RouterEvent {
		return RouterEvent{
			ID: id, TaskID: "task-1", RunID: "run-1",
			TurnID: turnID, StepID: stepID, StepKind: kind, StepSeq: seq,
		}
	}
	events := []RouterEvent{
		stepEvent("e-z", "turn-a", "step-z", RouterStepKindTool, 1),
		stepEvent("e-a", "turn-a", "step-a", RouterStepKindReply, 1),
		stepEvent("e-b", "turn-a", "step-b", RouterStepKindFile, 2),
		stepEvent("e-za", "turn-a", "step-zero-a", RouterStepKindGate, 0),
		stepEvent("e-zb", "turn-a", "step-zero-b", RouterStepKindTool, -3),
		stepEvent("e-z2", "turn-b", "step-z", RouterStepKindGate, 2),
	}
	want := []RouterStep{
		{StepID: "step-a", TurnID: "turn-a", Kind: RouterStepKindReply, Seq: 1, EventIDs: []string{"e-a"}},
		{StepID: "step-z", TurnID: "turn-a", Kind: RouterStepKindTool, Seq: 1, EventIDs: []string{"e-z"}},
		{StepID: "step-b", TurnID: "turn-a", Kind: RouterStepKindFile, Seq: 2, EventIDs: []string{"e-b"}},
		{StepID: "step-z", TurnID: "turn-b", Kind: RouterStepKindGate, Seq: 2, EventIDs: []string{"e-z2"}},
		{StepID: "step-zero-a", TurnID: "turn-a", Kind: RouterStepKindGate, Seq: 0, EventIDs: []string{"e-za"}},
		{StepID: "step-zero-b", TurnID: "turn-a", Kind: RouterStepKindTool, Seq: 0, EventIDs: []string{"e-zb"}},
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if !reflect.DeepEqual(projection.Steps, want) {
		t.Fatalf("steps = %+v, want %+v", projection.Steps, want)
	}

	reversed := make([]RouterEvent, 0, len(events))
	for i := len(events) - 1; i >= 0; i-- {
		reversed = append(reversed, events[i])
	}
	projection, err = ProjectRouterRun(reversed)
	if err != nil {
		t.Fatalf("ProjectRouterRun(reversed): %v", err)
	}
	if !reflect.DeepEqual(projection.Steps, want) {
		t.Fatalf("reversed steps = %+v, want %+v", projection.Steps, want)
	}
}

func TestProjectRouterRunPreservesChronologicalStepEventOrder(t *testing.T) {
	base := time.Date(2026, time.November, 30, 4, 0, 0, 0, time.UTC)
	events := []RouterEvent{
		{ID: "revt-z", TaskID: "task-1", RunID: "run-1", TurnID: "turn-a", StepID: "step-1", StepKind: RouterStepKindTool, CreatedAt: base},
		{ID: "revt-a", TaskID: "task-1", RunID: "run-1", TurnID: "turn-a", StepID: "step-1", StepKind: RouterStepKindTool, CreatedAt: base.Add(time.Second)},
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	want := []string{"revt-z", "revt-a"}
	if len(projection.Steps) != 1 || !reflect.DeepEqual(projection.Steps[0].EventIDs, want) {
		t.Fatalf("step event IDs = %+v, want chronological %+v", projection.Steps, want)
	}
}

func TestProjectRouterRunOrdersTiedStepsChronologically(t *testing.T) {
	base := time.Date(2026, time.November, 30, 4, 0, 0, 0, time.UTC)
	events := []RouterEvent{
		{ID: "revt-z", TaskID: "task-1", RunID: "run-1", TurnID: "turn-a", StepID: "step-z-first", StepKind: RouterStepKindTool, CreatedAt: base},
		{ID: "revt-a", TaskID: "task-1", RunID: "run-1", TurnID: "turn-a", StepID: "step-a-second", StepKind: RouterStepKindReply, CreatedAt: base.Add(time.Second)},
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Steps) != 2 || projection.Steps[0].StepID != "step-z-first" || projection.Steps[1].StepID != "step-a-second" {
		t.Fatalf("steps = %+v, want chronological step-z-first then step-a-second", projection.Steps)
	}
}

func TestRouterStoreGateWaitingUsesLegacyInstanceKeyForStepEnrichment(t *testing.T) {
	store := newRouterEventStore(t)
	ctx := context.Background()
	ev := baseRouterEvent(RouterEventGateWaiting, "gate-run:node-1:attempt-1")
	legacy, inserted, err := store.InsertEvent(ctx, ev)
	if err != nil || !inserted {
		t.Fatalf("insert legacy gate event: inserted=%v err=%v", inserted, err)
	}

	ev.ID = ""
	ev.StepID = "gate-run:node-1:attempt-1"
	ev.StepKind = RouterStepKindGate
	ev.StepSeq = 1
	enriched, inserted, err := store.InsertEvent(ctx, ev)
	if err != nil {
		t.Fatalf("insert stepped gate event: %v", err)
	}
	if inserted || enriched.ID != legacy.ID {
		t.Fatalf("legacy gate event was duplicated: inserted=%v got=%+v legacy=%+v", inserted, enriched, legacy)
	}
	events, err := store.ListEventsByTask(ctx, ev.TaskID)
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%d err=%v, want one ledger row", len(events), err)
	}
	if events[0].StepID != ev.StepID || events[0].StepKind != RouterStepKindGate || events[0].StepSeq != 1 {
		t.Fatalf("legacy gate row step = %q/%q/%d, want %q/gate/1", events[0].StepID, events[0].StepKind, events[0].StepSeq, ev.StepID)
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Steps) != 1 || projection.Steps[0].StepID != ev.StepID || projection.Steps[0].Kind != RouterStepKindGate {
		t.Fatalf("projected steps = %+v, want one enriched Gate Step", projection.Steps)
	}
}

func TestRouterStoreKeepsDistinctStepIDsWithSameEventInstance(t *testing.T) {
	store := newRouterEventStore(t)
	ctx := context.Background()
	first := baseRouterEvent(RouterEventTurnSettled, "shared-instance")
	first.StepID, first.StepKind = "step-1", RouterStepKindTool
	second := first
	second.ID = ""
	second.StepID = "step-2"

	if _, ok, err := store.InsertEvent(ctx, first); err != nil || !ok {
		t.Fatalf("insert first step: inserted=%v err=%v", ok, err)
	}
	if _, ok, err := store.InsertEvent(ctx, second); err != nil || !ok {
		t.Fatalf("insert distinct step: inserted=%v err=%v", ok, err)
	}
	events, err := store.ListEventsByTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v, want both distinct Step IDs", events)
	}
}

// 同一 TurnID+StepID 的有效元数据冲突只跳过该 Step：不报错，且与事件顺序无关。
func TestProjectRouterRunSkipsConflictingStepMetadata(t *testing.T) {
	stepEvent := func(id, stepID string, kind RouterStepKind, seq int) RouterEvent {
		return RouterEvent{
			ID: id, TaskID: "task-1", RunID: "run-1", TurnID: "turn-a",
			StepID: stepID, StepKind: kind, StepSeq: seq,
		}
	}
	cases := []struct {
		name   string
		events []RouterEvent
	}{
		{
			name: "kind conflict",
			events: []RouterEvent{
				stepEvent("e1", "step-1", RouterStepKindTool, 1),
				stepEvent("e2", "step-1", RouterStepKindGate, 1),
			},
		},
		{
			name: "seq conflict",
			events: []RouterEvent{
				stepEvent("e1", "step-1", RouterStepKindTool, 1),
				stepEvent("e2", "step-1", RouterStepKindTool, 2),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			projection, err := ProjectRouterRun(tc.events)
			if err != nil {
				t.Fatalf("ProjectRouterRun: %v", err)
			}
			if len(projection.Steps) != 0 {
				t.Fatalf("conflicting step was projected: %+v", projection.Steps)
			}
			if len(projection.Turns) != 1 || projection.Turns[0].ID != "turn-a" {
				t.Fatalf("conflict erased turns: %+v", projection.Turns)
			}
			reversed := []RouterEvent{tc.events[1], tc.events[0]}
			other, err := ProjectRouterRun(reversed)
			if err != nil {
				t.Fatalf("ProjectRouterRun(reversed): %v", err)
			}
			if !reflect.DeepEqual(other.Steps, projection.Steps) {
				t.Fatalf("skip depends on event order: %+v vs %+v", projection.Steps, other.Steps)
			}
		})
	}
}

// 两处冲突只跳过各自 Step，其他 Turn/segment 与正常 Step 不受影响。
func TestProjectRouterRunSkipsConflictsWithoutDroppingTrajectory(t *testing.T) {
	stepEvent := func(id, turnID, segmentID, stepID string, kind RouterStepKind, seq int) RouterEvent {
		return RouterEvent{
			ID: id, TaskID: "task-1", RunID: "run-1", TurnID: turnID,
			ExecutionSegment: segmentID, StepID: stepID, StepKind: kind, StepSeq: seq,
		}
	}
	events := []RouterEvent{
		stepEvent("e1", "turn-a", "seg-a", "conflict-kind", RouterStepKindTool, 1),
		stepEvent("e2", "turn-a", "seg-a", "conflict-kind", RouterStepKindGate, 1),
		stepEvent("e3", "turn-b", "seg-b", "conflict-seq", RouterStepKindFile, 2),
		stepEvent("e4", "turn-b", "seg-b", "conflict-seq", RouterStepKindFile, 5),
		stepEvent("e5", "turn-c", "seg-c", "ok", RouterStepKindReply, 3),
	}
	want := []RouterStep{
		{StepID: "ok", TurnID: "turn-c", Kind: RouterStepKindReply, Seq: 3, EventIDs: []string{"e5"}},
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if !reflect.DeepEqual(projection.Steps, want) {
		t.Fatalf("steps = %+v, want %+v", projection.Steps, want)
	}
	if len(projection.Turns) != 3 {
		t.Fatalf("turns = %+v, want all 3 turns", projection.Turns)
	}
	if len(projection.Segments) != 3 {
		t.Fatalf("segments = %+v, want all 3 segments", projection.Segments)
	}
	reversed := make([]RouterEvent, 0, len(events))
	for i := len(events) - 1; i >= 0; i-- {
		reversed = append(reversed, events[i])
	}
	other, err := ProjectRouterRun(reversed)
	if err != nil {
		t.Fatalf("ProjectRouterRun(reversed): %v", err)
	}
	if !reflect.DeepEqual(other.Steps, want) {
		t.Fatalf("reversed steps = %+v, want %+v", other.Steps, want)
	}
}
