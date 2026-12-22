package kanban

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func newPendingAskTestStore(t *testing.T) *PendingAskStore {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "pending-asks.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(pendingAsksDDL); err != nil {
		t.Fatalf("apply pendingAsksDDL: %v", err)
	}
	store := NewPendingAskStore(db)
	store.now = func() time.Time { return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC) }
	return store
}

func pendingAskNodeQuestionInput() PendingAskCreate {
	return PendingAskCreate{
		TaskID:     "task-1",
		RunflowID:  "run-1",
		NodeID:     "node-1",
		Source:     PendingAskSourceNode,
		Kind:       PendingAskKindQuestion,
		SessionKey: "sess-node-1",
		ToolCallID: "call-1",
		Questions: []PendingAskQuestion{{
			ID:       "q_0",
			Question: "Use SQLite or PostgreSQL?",
			Options: []PendingAskOption{
				{ID: "o_0", Label: "SQLite"},
				{ID: "o_1", Label: "PostgreSQL"},
			},
		}},
	}
}

func pendingAskApprovalInput() PendingAskCreate {
	return PendingAskCreate{
		TaskID:             "task-1",
		RunflowID:          "run-1",
		NodeID:             "gate-1",
		Source:             PendingAskSourceWorkflowGate,
		Kind:               PendingAskKindApproval,
		SessionKey:         "",
		ToolCallID:         "",
		ActionTarget:       map[string]any{"task_id": "task-1", "node_id": "gate-1"},
		ActionKind:         "workflow.continue",
		ActionPayload:      map[string]any{"approved": true},
		ActionPrecondition: map[string]any{"source_revision": "rev-1"},
		ActionSummary:      "Continue workflow node gate-1",
		ActionReason:       "Human gate reached",
		UserID:             "user-1",
		OriginNode:         "node-router",
		RootID:             "root-1",
		CallerRole:         "router",
		CallerAgent:        "claude",
		CallerOrigin:       "kanban",
		AuthorizedScope:    []string{"workflow:continue"},
	}
}

func TestPendingAsksDDLShape(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "shape.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(pendingAsksDDL); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if _, err := db.Exec(pendingAsksDDL); err != nil {
		t.Fatalf("second apply must be idempotent: %v", err)
	}
	rows, err := db.Query(`PRAGMA table_info(pending_asks)`)
	if err != nil {
		t.Fatalf("pragma: %v", err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, typ, dflt  sql.NullString
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan pragma: %v", err)
		}
		cols[name.String] = true
	}
	for _, want := range []string{
		"id", "task_id", "runflow_id", "node_id", "source", "kind",
		"session_key", "tool_call_id", "questions_json",
		"action_target_json", "action_kind", "action_payload_json", "action_precondition_json",
		"user_id", "origin_node", "root_id", "caller_role", "caller_agent", "caller_origin",
		"authorized_scope_json", "expires_at",
		"status", "answer_json", "answer_claim_token", "execution_claim_token",
		"created_at", "updated_at",
	} {
		if !cols[want] {
			t.Errorf("pending_asks missing column %q", want)
		}
	}
	for _, forbidden := range []string{"audience", "excluded_options_json", "escalated_at", "parent_ask_id"} {
		if cols[forbidden] {
			t.Errorf("pending_asks must not have column %q", forbidden)
		}
	}
}

func TestPendingAskCreateAndQueryBySourceOwnership(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()

	nodeAsk, err := store.CreatePendingAsk(ctx, pendingAskNodeQuestionInput())
	if err != nil {
		t.Fatalf("create node ask: %v", err)
	}
	if nodeAsk.ID == "" || !strings.HasPrefix(nodeAsk.ID, "ask_") {
		t.Fatalf("generated id = %q, want ask_ prefix", nodeAsk.ID)
	}
	if nodeAsk.Status != PendingAskStatusPending || !nodeAsk.CreatedAt.Equal(store.now()) {
		t.Fatalf("status/created = %q/%v", nodeAsk.Status, nodeAsk.CreatedAt)
	}
	if len(nodeAsk.Questions) != 1 || nodeAsk.Questions[0].ID != "q_0" || len(nodeAsk.Questions[0].Options) != 2 {
		t.Fatalf("questions not preserved: %#v", nodeAsk.Questions)
	}

	routerAskIn := pendingAskNodeQuestionInput()
	routerAskIn.ID = "ask-fixed"
	routerAskIn.Source = PendingAskSourceRouter
	routerAskIn.NodeID = ""
	routerAskIn.SessionKey = "sess-router-1"
	routerAskIn.ToolCallID = "call-router-1"
	routerAskIn.DecisionID = "decision-1"
	routerAskIn.CreatedAt = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	routerAsk, err := store.CreatePendingAsk(ctx, routerAskIn)
	if err != nil {
		t.Fatalf("create router ask: %v", err)
	}
	if routerAsk.ID != "ask-fixed" || !routerAsk.CreatedAt.Equal(routerAskIn.CreatedAt) {
		t.Fatalf("explicit id/created not preserved: %#v", routerAsk)
	}

	dupDecisionIn := routerAskIn
	dupDecisionIn.ID = "ask-other-id"
	dupDecision, err := store.CreatePendingAsk(ctx, dupDecisionIn)
	if err != nil {
		t.Fatalf("idempotent decision create: %v", err)
	}
	if dupDecision.ID != "ask-fixed" {
		t.Fatalf("decision_id duplicate returned %q, want existing ask-fixed", dupDecision.ID)
	}

	approvalIn := pendingAskApprovalInput()
	approvalIn.CreatedAt = time.Date(2026, 12, 19, 12, 2, 0, 0, time.UTC)
	approvalIn.ExpiresAt = ptrTime(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	approval, err := store.CreatePendingAsk(ctx, approvalIn)
	if err != nil {
		t.Fatalf("create approval: %v", err)
	}
	if approval.Kind != PendingAskKindApproval || approval.ActionKind != "workflow.continue" {
		t.Fatalf("approval fields: %#v", approval)
	}
	if approval.ActionTarget["node_id"] != "gate-1" ||
		approval.ActionPayload["approved"] != true ||
		approval.ActionPrecondition["source_revision"] != "rev-1" {
		t.Fatalf("action maps not round-tripped: %#v / %#v / %#v",
			approval.ActionTarget, approval.ActionPayload, approval.ActionPrecondition)
	}
	if approval.UserID != "user-1" || approval.OriginNode != "node-router" ||
		approval.RootID != "root-1" || approval.CallerRole != "router" ||
		approval.CallerAgent != "claude" || approval.CallerOrigin != "kanban" ||
		!reflect.DeepEqual(approval.AuthorizedScope, []string{"workflow:continue"}) {
		t.Fatalf("identity fields not round-tripped: %#v", approval)
	}
	if approval.ExpiresAt == nil || !approval.ExpiresAt.Equal(*approvalIn.ExpiresAt) {
		t.Fatalf("expires_at = %v, want %v", approval.ExpiresAt, approvalIn.ExpiresAt)
	}

	sessionQuestionIn := pendingAskNodeQuestionInput()
	sessionQuestionIn.CreatedAt = time.Date(2026, 12, 19, 12, 1, 0, 0, time.UTC)
	sessionQuestionIn.TaskID = ""
	sessionQuestionIn.RunflowID = ""
	sessionQuestionIn.NodeID = ""
	sessionQuestionIn.Source = PendingAskSourceSession
	sessionQuestionIn.SessionKey = "sess-plain-1"
	sessionQuestionIn.ToolCallID = "call-plain-1"
	sessionQuestion, err := store.CreatePendingAsk(ctx, sessionQuestionIn)
	if err != nil {
		t.Fatalf("create session question: %v", err)
	}

	actionApprovalIn := pendingAskApprovalInput()
	actionApprovalIn.CreatedAt = time.Date(2026, 12, 19, 12, 3, 0, 0, time.UTC)
	actionApprovalIn.TaskID = "task-2"
	actionApprovalIn.RunflowID = ""
	actionApprovalIn.NodeID = ""
	actionApprovalIn.Source = PendingAskSourceActionGate
	actionApprovalIn.ActionKind = "git.merge_and_push"
	actionApprovalIn.ActionSummary = "Merge and push"
	actionApprovalIn.ToolCallID = "call-action"
	actionApproval, err := store.CreatePendingAsk(ctx, actionApprovalIn)
	if err != nil {
		t.Fatalf("create action approval: %v", err)
	}
	if actionApproval.Source != PendingAskSourceActionGate {
		t.Fatalf("source = %q", actionApproval.Source)
	}

	cases := []struct {
		name   string
		filter PendingAskFilter
		want   []string
	}{
		{"by source node", PendingAskFilter{Source: PendingAskSourceNode}, []string{nodeAsk.ID}},
		{"by source router", PendingAskFilter{Source: PendingAskSourceRouter}, []string{routerAsk.ID}},
		{"by kind approval open", PendingAskFilter{Kind: PendingAskKindApproval}, []string{approval.ID, actionApproval.ID}},
		{"by task", PendingAskFilter{TaskID: "task-1"}, []string{routerAsk.ID, nodeAsk.ID, approval.ID}},
		{"by runflow", PendingAskFilter{TaskID: "task-1", RunflowID: "run-1", Kind: PendingAskKindApproval}, []string{approval.ID}},
		{"by runflow questions", PendingAskFilter{TaskID: "task-1", RunflowID: "run-1", Kind: PendingAskKindQuestion}, []string{routerAsk.ID, nodeAsk.ID}},
		{"by node", PendingAskFilter{TaskID: "task-1", NodeID: "node-1"}, []string{nodeAsk.ID}},
		{"by session", PendingAskFilter{SessionKey: "sess-plain-1"}, []string{sessionQuestion.ID}},
		{"by tool call", PendingAskFilter{SessionKey: "sess-router-1", ToolCallID: "call-router-1"}, []string{routerAsk.ID}},
		{"by user", PendingAskFilter{UserID: "user-1", TaskID: "task-1"}, []string{approval.ID}},
		{"by root", PendingAskFilter{RootID: "root-1", Kind: PendingAskKindApproval}, []string{approval.ID, actionApproval.ID}},
		{"limit", PendingAskFilter{TaskID: "task-1", Limit: 1}, []string{routerAsk.ID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.ListPendingAsks(ctx, tc.filter)
			if err != nil {
				t.Fatalf("ListPendingAsks: %v", err)
			}
			var ids []string
			for _, ask := range got {
				ids = append(ids, ask.ID)
			}
			if !reflect.DeepEqual(ids, tc.want) {
				t.Fatalf("ids = %v, want %v", ids, tc.want)
			}
		})
	}

	idDup := pendingAskNodeQuestionInput()
	idDup.ID = nodeAsk.ID
	if _, err := store.CreatePendingAsk(ctx, idDup); !errors.Is(err, ErrPendingAskExists) {
		t.Fatalf("duplicate id err = %v, want ErrPendingAskExists", err)
	}
	got, err := store.GetPendingAsk(ctx, nodeAsk.ID)
	if err != nil || got.ID != nodeAsk.ID {
		t.Fatalf("get = %#v, %v", got, err)
	}
	byDecision, err := store.GetPendingAskByDecisionID(ctx, "decision-1")
	if err != nil || byDecision.ID != routerAsk.ID {
		t.Fatalf("by decision = %#v, %v", byDecision, err)
	}
	if _, err := store.GetPendingAsk(ctx, "missing"); !errors.Is(err, ErrPendingAskNotFound) {
		t.Fatalf("missing err = %v", err)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestPendingAskCreateValidation(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()
	cases := []struct {
		name string
		in   PendingAskCreate
	}{
		{
			name: "node source cannot create approval",
			in: func() PendingAskCreate {
				in := pendingAskApprovalInput()
				in.Source = PendingAskSourceNode
				return in
			}(),
		},
		{
			name: "router source cannot create approval",
			in: func() PendingAskCreate {
				in := pendingAskApprovalInput()
				in.Source = PendingAskSourceRouter
				return in
			}(),
		},
		{
			name: "workflow gate cannot create question",
			in: func() PendingAskCreate {
				in := pendingAskNodeQuestionInput()
				in.Source = PendingAskSourceWorkflowGate
				return in
			}(),
		},
		{
			name: "action gate cannot create question",
			in: func() PendingAskCreate {
				in := pendingAskNodeQuestionInput()
				in.Source = PendingAskSourceActionGate
				return in
			}(),
		},
		{
			name: "node question requires task node session and tool call",
			in: func() PendingAskCreate {
				in := pendingAskNodeQuestionInput()
				in.ToolCallID = ""
				return in
			}(),
		},
		{
			name: "router question requires task",
			in: func() PendingAskCreate {
				in := pendingAskNodeQuestionInput()
				in.Source = PendingAskSourceRouter
				in.TaskID = ""
				return in
			}(),
		},
		{
			name: "session question requires session key",
			in: func() PendingAskCreate {
				in := pendingAskNodeQuestionInput()
				in.Source = PendingAskSourceSession
				in.TaskID = ""
				in.NodeID = ""
				in.SessionKey = ""
				return in
			}(),
		},
		{
			name: "workflow gate approval requires runflow and node",
			in: func() PendingAskCreate {
				in := pendingAskApprovalInput()
				in.NodeID = ""
				return in
			}(),
		},
		{
			name: "action gate approval requires ownership anchor",
			in: func() PendingAskCreate {
				in := pendingAskApprovalInput()
				in.Source = PendingAskSourceActionGate
				in.TaskID, in.RunflowID, in.NodeID, in.SessionKey, in.RootID = "", "", "", "", ""
				return in
			}(),
		},
		{
			name: "approval requires user identity",
			in: func() PendingAskCreate {
				in := pendingAskApprovalInput()
				in.UserID = ""
				return in
			}(),
		},
		{
			name: "approval requires action kind",
			in: func() PendingAskCreate {
				in := pendingAskApprovalInput()
				in.ActionKind = " "
				return in
			}(),
		},
		{
			name: "approval cannot carry questions",
			in: func() PendingAskCreate {
				in := pendingAskApprovalInput()
				in.Questions = pendingAskNodeQuestionInput().Questions
				return in
			}(),
		},
		{
			name: "question cannot carry action fields",
			in: func() PendingAskCreate {
				in := pendingAskNodeQuestionInput()
				in.ActionKind = "session.delete"
				return in
			}(),
		},
		{
			name: "invalid source",
			in: func() PendingAskCreate {
				in := pendingAskNodeQuestionInput()
				in.Source = "audience"
				return in
			}(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.CreatePendingAsk(ctx, tc.in); !errors.Is(err, ErrPendingAskInvalid) {
				t.Fatalf("err = %v, want ErrPendingAskInvalid", err)
			}
		})
	}

	var nilStore *PendingAskStore
	if _, err := nilStore.GetPendingAsk(ctx, "x"); !errors.Is(err, ErrPendingAskStoreNotReady) {
		t.Fatalf("nil store err = %v", err)
	}
}
