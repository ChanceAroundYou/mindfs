package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const routerEventColumnsWithoutParentTurn = `id, root_id, task_id, run_id, kind, instance_key, unique_key,
user_activity_id, turn_id, chain_depth, source_decision_id, attempt, event_schema, category, subtype,
parent_event_id, node_id, execution_segment, agent, harness, model, trigger, purpose, summary,
artifact_ref, payload_json, status, claimed_by, claimed_at, completed_at, last_error, created_at, updated_at`

// parent_turn_id 是事件账本上的可选字段：空表示根 Agent Turn，非空只是一条
// 指向另一个 Turn 的关系，不要求父 Turn 已经出现在同一批事件里。

func TestRouterEventParentTurnIDRoundTrips(t *testing.T) {
	store := newRouterEventStore(t)
	ctx := context.Background()
	ev := baseRouterEvent(RouterEventTurnSettled, "turn-child")
	ev.TurnID = "turn-child"
	ev.ParentTurnID = "  turn-parent  "
	got := mustInsertRouterEvent(t, store, ev)
	if got.ParentTurnID != "turn-parent" {
		t.Fatalf("inserted parent_turn_id = %q, want trimmed %q", got.ParentTurnID, "turn-parent")
	}

	byKey, err := store.eventByUniqueKey(ctx, got.UniqueKey)
	if err != nil {
		t.Fatalf("eventByUniqueKey: %v", err)
	}
	if byKey.ParentTurnID != "turn-parent" {
		t.Fatalf("eventByUniqueKey parent_turn_id = %q, want %q", byKey.ParentTurnID, "turn-parent")
	}
	byTask, err := store.ListEventsByTask(ctx, ev.TaskID)
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	if len(byTask) != 1 || byTask[0].ParentTurnID != "turn-parent" {
		t.Fatalf("ListEventsByTask parent_turn_id = %+v, want one event linked to parent", byTask)
	}
	pending, err := store.ListPendingEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListPendingEvents: %v", err)
	}
	if len(pending) != 1 || pending[0].ParentTurnID != "turn-parent" {
		t.Fatalf("ListPendingEvents parent_turn_id = %+v, want one event linked to parent", pending)
	}

	root := baseRouterEvent(RouterEventTurnSettled, "turn-root")
	root.TurnID = "turn-root"
	mustInsertRouterEvent(t, store, root)
	all, err := store.ListEventsByTask(ctx, ev.TaskID)
	if err != nil {
		t.Fatalf("second ListEventsByTask: %v", err)
	}
	for _, row := range all {
		if row.TurnID == "turn-root" && row.ParentTurnID != "" {
			t.Fatalf("root event parent_turn_id = %q, want empty", row.ParentTurnID)
		}
	}
}

func TestRouterEventParentTurnIDMigratesLegacyRowsToEmpty(t *testing.T) {
	db, err := sql.Open("sqlite", t.TempDir()+"/legacy-parent-turn.db")
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer db.Close()
	stamp := time.Now().UTC().Format(routerTimeLayout)
	// 建一张尚无 parent_turn_id 的旧表，并写入一条旧事件。
	if _, err := db.Exec(`
CREATE TABLE router_events (
  id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  instance_key TEXT NOT NULL,
  unique_key TEXT NOT NULL,
  user_activity_id TEXT NOT NULL DEFAULT '',
  turn_id TEXT NOT NULL DEFAULT '',
  chain_depth INTEGER NOT NULL DEFAULT 0,
  source_decision_id TEXT NOT NULL DEFAULT '',
  attempt INTEGER NOT NULL DEFAULT 0,
  event_schema TEXT NOT NULL DEFAULT '',
  category TEXT NOT NULL DEFAULT '',
  subtype TEXT NOT NULL DEFAULT '',
  parent_event_id TEXT NOT NULL DEFAULT '',
  node_id TEXT NOT NULL DEFAULT '',
  execution_segment TEXT NOT NULL DEFAULT '',
  agent TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  trigger TEXT NOT NULL DEFAULT '',
  purpose TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  artifact_ref TEXT NOT NULL DEFAULT '',
  payload_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL,
  claimed_by TEXT NOT NULL DEFAULT '',
  claimed_at TEXT NOT NULL DEFAULT '',
  completed_at TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(unique_key)
)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	legacy := baseRouterEvent(RouterEventTurnSettled, "legacy-turn")
	legacy.ID = "revt-legacy"
	legacy.UniqueKey = RouterEventUniqueKey(legacy.TaskID, legacy.RunID, legacy.Kind, legacy.InstanceKey)
	if _, err := db.Exec(`INSERT INTO router_events (`+routerEventColumnsWithoutParentTurn+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		legacy.ID, legacy.RootID, legacy.TaskID, legacy.RunID, string(legacy.Kind), legacy.InstanceKey, legacy.UniqueKey,
		legacy.UserActivityID, legacy.TurnID, legacy.ChainDepth, legacy.SourceDecisionID, legacy.Attempt,
		legacy.EventSchema, legacy.Category, legacy.Subtype, legacy.ParentEventID, legacy.NodeID, legacy.ExecutionSegment,
		legacy.Agent, legacy.Harness, legacy.Model, legacy.Trigger, legacy.Purpose, legacy.Summary, legacy.ArtifactRef,
		legacy.PayloadJSON, legacy.Status, legacy.ClaimedBy, legacy.ClaimedAt, legacy.CompletedAt, legacy.LastError,
		stamp, stamp); err != nil {
		t.Fatalf("insert legacy event: %v", err)
	}

	if err := migrateRouterEventTable(db); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	var notNull, pk int
	var dflt sql.NullString
	if err := db.QueryRow(`SELECT "notnull", dflt_value, pk FROM pragma_table_info('router_events') WHERE name = 'parent_turn_id'`).
		Scan(&notNull, &dflt, &pk); err != nil {
		t.Fatalf("parent_turn_id column missing after migration: %v", err)
	}
	if !dflt.Valid || dflt.String != "''" {
		t.Fatalf("parent_turn_id default = %v, want empty string", dflt)
	}

	store := NewRouterStore(db)
	loaded, err := store.eventByUniqueKey(context.Background(), legacy.UniqueKey)
	if err != nil {
		t.Fatalf("read legacy event: %v", err)
	}
	if loaded.ParentTurnID != "" {
		t.Fatalf("legacy parent_turn_id = %q, want empty", loaded.ParentTurnID)
	}
	child := baseRouterEvent(RouterEventTurnSettled, "turn-new-child")
	child.TurnID = "turn-new-child"
	child.ParentTurnID = "turn-parent"
	if _, inserted, err := store.InsertEvent(context.Background(), child); err != nil || !inserted {
		t.Fatalf("insert after migration: inserted=%v err=%v", inserted, err)
	}
	if err := migrateRouterEventTable(db); err != nil {
		t.Fatalf("second migration: %v", err)
	}
	events, err := store.ListEventsByTask(context.Background(), legacy.TaskID)
	if err != nil {
		t.Fatalf("ListEventsByTask after migration: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events after migration = %d, want 2", len(events))
	}
	for _, ev := range events {
		if ev.TurnID == "turn-new-child" && ev.ParentTurnID != "turn-parent" {
			t.Fatalf("new event parent_turn_id = %q, want %q", ev.ParentTurnID, "turn-parent")
		}
	}
}

func TestProjectRouterRunParentTurnKeepsKnownAndUnknownLinks(t *testing.T) {
	events := []RouterEvent{
		{ID: "e-root", TaskID: "task-1", RunID: "run-1", TurnID: "turn-root", ExecutionSegment: "seg-1", Status: RouterEventDone, Kind: RouterEventTurnSettled},
		{ID: "e-child", TaskID: "task-1", RunID: "run-1", TurnID: "turn-child", ParentTurnID: "turn-root", ExecutionSegment: "seg-1", Status: RouterEventDone, Kind: RouterEventTurnSettled},
		{ID: "e-orphan", TaskID: "task-1", RunID: "run-1", TurnID: "turn-orphan", ParentTurnID: "turn-missing", ExecutionSegment: "seg-1", Status: RouterEventPending, Kind: RouterEventTurnSettled},
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	byID := map[string]RouterAgentTurn{}
	for _, turn := range projection.Turns {
		byID[turn.ID] = turn
	}
	if len(projection.Turns) != 3 {
		t.Fatalf("turns = %+v, want 3 real turns and no synthetic parent", projection.Turns)
	}
	if byID["turn-root"].ParentTurnID != "" {
		t.Fatalf("root parent_turn_id = %q, want empty", byID["turn-root"].ParentTurnID)
	}
	if byID["turn-child"].ParentTurnID != "turn-root" {
		t.Fatalf("child parent_turn_id = %q, want turn-root", byID["turn-child"].ParentTurnID)
	}
	if byID["turn-orphan"].ParentTurnID != "turn-missing" {
		t.Fatalf("unknown parent_turn_id = %q, want original link preserved", byID["turn-orphan"].ParentTurnID)
	}
	encoded, err := json.Marshal(projection.Turns)
	if err != nil {
		t.Fatalf("marshal turns: %v", err)
	}
	if !strings.Contains(string(encoded), `"parent_turn_id":"turn-root"`) {
		t.Fatalf("wire shape = %s, want parent_turn_id preserved", encoded)
	}
}

func TestProjectRouterRunParentTurnOutOfOrderAndDuplicateEvents(t *testing.T) {
	events := []RouterEvent{
		{ID: "e-child", TaskID: "task-1", RunID: "run-1", TurnID: "turn-child", ParentTurnID: "turn-root", CreatedAt: time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)},
		{ID: "e-root", TaskID: "task-1", RunID: "run-1", TurnID: "turn-root", CreatedAt: time.Date(2026, 11, 30, 1, 1, 0, 0, time.UTC)},
		{ID: "e-child", TaskID: "task-1", RunID: "run-1", TurnID: "turn-child", ParentTurnID: "turn-root", CreatedAt: time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)},
	}
	projection, err := ProjectRouterRun(events)
	if err != nil {
		t.Fatalf("ProjectRouterRun: %v", err)
	}
	if len(projection.Turns) != 2 {
		t.Fatalf("turns = %+v, want 2", projection.Turns)
	}
	for _, turn := range projection.Turns {
		if turn.ID == "turn-child" {
			if turn.ParentTurnID != "turn-root" {
				t.Fatalf("out-of-order child parent_turn_id = %q, want turn-root", turn.ParentTurnID)
			}
			if len(turn.EventIDs) != 1 {
				t.Fatalf("duplicate event ids = %+v, want one", turn.EventIDs)
			}
		}
	}
}
