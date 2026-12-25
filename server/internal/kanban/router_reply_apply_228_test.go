package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestLCReplyApply228 钉住 Project Router 2b 的记录 → 应用 → 超时恢复接线：
// 工具只记 recorded，不能提前投影或把用户问题标成已回答；真实 ApplyRouteActions
// 成功后才记账；超时补欠答只补一次，重投不重放旧动作，纠偏消息保持可见。
func TestLCReplyApply228(t *testing.T) {
	t.Run("recorded_is_not_answered_before_apply", func(t *testing.T) {
		ctx := context.Background()
		f := newRouteFixture(t, RouterModeRoute)
		const raw = "用户原问题：先不要删除 worktree"
		msg, _, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{
			RootID: f.rootID, TaskID: "task-1", Body: raw, Defer: true,
			Source: "desktop", Origin: "user_input", Timeline: "task-1", ReplyID: "seed-228-rec",
		})
		if err != nil {
			t.Fatalf("PostTaskMessage: %v", err)
		}
		RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{
			MessageID: msg.ID, RootID: f.rootID, TaskID: "task-1",
			ContextKey: ProjectTaskContextKey("task-1"), TurnID: "msg:" + msg.ID,
			ReplyID: "seed-228-rec", Source: "desktop", Origin: "user_input", Timeline: "task-1", RawBody: raw,
		})
		RecordRouterPendingInputForTask(ctx, f.store.db, f.rootID, "task-1", msg.ID, "desktop", raw)
		brief := &SituationBrief{
			Task: RouterBriefTask{ID: "task-1", RootID: f.rootID, Name: "任务", Status: StatusRunning},
			Trigger: RouterBriefTrigger{
				Kind: RouterTriggerUserMessage, Ref: msg.ID,
				UserMessage: &RouterBriefUserMessage{ID: msg.ID, Body: raw},
			},
		}
		collector := newRouterTurnCollector(RouterConfig{})
		configureRouterTurnScopeFromBrief(collector, brief, false)
		env := &routerToolEnv{store: f.store, brief: brief, collector: collector}
		if _, err := env.sayTool().Handler(ctx, json.RawMessage(`{"body":"先记录，尚未应用"}`)); err != nil {
			t.Fatalf("say handler: %v", err)
		}
		ledger := routerReplyLedgerForDB(f.store.db)
		replies, err := ledger.Replies(ctx, f.rootID, "task-1")
		if err != nil || len(replies) != 1 {
			t.Fatalf("Replies after record = %+v err=%v, want one recorded row", replies, err)
		}
		if replies[0].State != RouterReplyStateRecorded {
			t.Fatalf("state after record = %q, want %q (not projected before apply)", replies[0].State, RouterReplyStateRecorded)
		}
		pending, err := ledger.PendingUserInputs(ctx, f.rootID, "task-1")
		if err != nil || len(pending) != 1 {
			t.Fatalf("PendingUserInputs = %+v err=%v, want one pending question", pending, err)
		}
		if pending[0].State != "pending" || pending[0].AnsweredReplyID != "" {
			t.Fatalf("pending after record = %+v, want still pending with no answer", pending[0])
		}

		// 任务已终态：真实 ApplyRouteActions 必须拒绝动作，用户问题与账本都保持未答。
		if err := f.store.UpdateTaskStatus(ctx, "task-1", StatusCancelled, false); err != nil {
			t.Fatalf("UpdateTaskStatus: %v", err)
		}
		rawBrief, err := json.Marshal(brief)
		if err != nil {
			t.Fatal(err)
		}
		actions := collector.snapshot()
		decision := &RouterDecision{
			ID: "rdec-lc228-rejected", TaskID: "task-1", RootID: f.rootID,
			UserMessage: &RouterUserMessage{ID: msg.ID, Body: raw},
			TriggerKind: RouterTriggerUserMessage, TriggerRef: msg.ID, TurnID: "msg:" + msg.ID,
			BriefJSON: string(rawBrief), Actions: actions, Status: RouterDecisionApplying,
		}
		store := NewRouterStore(f.store.db)
		if err := store.InsertDecision(ctx, decision); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
		if err := store.UpdateDecisionResult(ctx, decision.ID, decision.Status, decision.Actions, decision.RouterSessionKey, decision.Agreement, decision.Error, decision.LatencyMS, decision.PromptTokens, decision.CompletionTokens); err != nil {
			t.Fatalf("UpdateDecisionResult: %v", err)
		}
		if err := f.activity.ApplyRouteActions(ctx, decision); err == nil {
			t.Fatal("ApplyRouteActions succeeded on terminal task, want rejection")
		}
		replies, err = ledger.Replies(ctx, f.rootID, "task-1")
		if err != nil || len(replies) != 1 || replies[0].State != RouterReplyStateRecorded {
			t.Fatalf("state after rejected apply = %+v err=%v, want still recorded", replies, err)
		}
		pending, err = ledger.PendingUserInputs(ctx, f.rootID, "task-1")
		if err != nil || len(pending) != 1 || pending[0].State != "pending" {
			t.Fatalf("pending after rejected apply = %+v err=%v, want still pending", pending, err)
		}
	})

	t.Run("timeout_supplement_replay_and_correction", func(t *testing.T) {
		ctx := context.Background()
		f := newRouteFixture(t, RouterModeRoute)
		f.svc.SetRouterAgent(&failingRouterAgent{
			calls: []scriptedRouterCall{{
				tool: "router_start_runflow",
				args: map[string]any{"body": "开始修复登录"},
			}},
			cause: wrappedDeadline(),
		})
		const firstRaw = "请修复登录，但先别删 worktree"
		firstMsg, _, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{
			RootID: f.rootID, TaskID: "task-1", Body: firstRaw,
			Source: "desktop", Origin: "user_input", Timeline: "task-1", ReplyID: "seed-228-t1",
		})
		if err != nil {
			t.Fatalf("PostTaskMessage first: %v", err)
		}
		decision := f.waitDecision(t, RouterDecisionApplied)
		if body := routerNoteBody(t, *waitTimeoutNotice(t, f, ctx)); !strings.Contains(body, "1 个动作") {
			t.Fatalf("generated notice counted as a recorded tool: %s", body)
		}
		if len(decision.Actions) != 2 ||
			decision.Actions[0].Kind != RouterActionMessageAgent ||
			decision.Actions[1].Kind != RouterActionSay || !decision.Actions[1].Synthetic {
			t.Fatalf("salvaged actions = %+v, want tool action + one synthetic supplement say", decision.Actions)
		}
		if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
			t.Fatalf("WaitActivityTurnsIdle: %v", err)
		}
		if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
			t.Fatalf("WaitRunflowIdle: %v", err)
		}
		if f.nodeRunner.runCalls != 1 {
			t.Fatalf("workflow executor runs = %d, want exactly one", f.nodeRunner.runCalls)
		}
		if runs := f.runs(t); len(runs) != 1 {
			t.Fatalf("runs = %d, want exactly one", len(runs))
		}
		ledger := routerReplyLedgerForDB(f.store.db)
		replies, err := ledger.Replies(ctx, f.rootID, "task-1")
		if err != nil || len(replies) != 2 {
			t.Fatalf("Replies = %+v err=%v, want tool + supplement rows", replies, err)
		}
		replyIDs := map[string]string{}
		for _, rec := range replies {
			want := RouterReplyStateApplied
			if rec.Kind == string(RouterActionSay) || rec.Kind == string(RouterActionAskUser) {
				want = RouterReplyStateProjected
			}
			if rec.State != want {
				t.Fatalf("reply %+v state = %q, want %q", rec, rec.State, want)
			}
			replyIDs[rec.Kind] = rec.ReplyID
		}
		pending, err := ledger.PendingUserInputs(ctx, f.rootID, "task-1")
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending after supplement = %+v err=%v, want original question answered once", pending, err)
		}
		var firstState, firstAnswered string
		if err := f.store.db.QueryRowContext(ctx, `
SELECT state, answered_reply_id FROM router_pending_user_inputs
WHERE root_id = ? AND scope_key = ? AND message_id = ?`,
			f.rootID, "task-1", firstMsg.ID).Scan(&firstState, &firstAnswered); err != nil {
			t.Fatalf("query original pending: %v", err)
		}
		if firstState != "answered" || firstAnswered != replyIDs[string(RouterActionSay)] {
			t.Fatalf("original pending state=%q answered=%q, want answered by supplement %q",
				firstState, firstAnswered, replyIDs[string(RouterActionSay)])
		}

		// 纠偏在旧动作应用后到达：新指令保留为待答，不被旧回复吞掉。
		const correction = "纠偏：已经合并不必再合并，保留 worktree"
		corrMsg, queued, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{
			RootID: f.rootID, TaskID: "task-1", Body: correction, Defer: true,
			Source: "desktop", Origin: "user_input", Timeline: "task-1", ReplyID: "seed-228-t2",
		})
		if err != nil || !queued {
			t.Fatalf("PostTaskMessage correction queued=%v err=%v", queued, err)
		}
		RecordRouterPendingInputForTask(ctx, f.store.db, f.rootID, "task-1", corrMsg.ID, "desktop", correction)

		replay := func() {
			t.Helper()
			if _, err := f.store.db.ExecContext(ctx, `UPDATE router_decisions SET status=?,applied_seq=0 WHERE id=?`, RouterDecisionApplying, decision.ID); err != nil {
				t.Fatalf("reset decision: %v", err)
			}
			loaded, err := NewRouterStore(f.store.db).DecisionByTurn(ctx, "task-1", decision.TurnID)
			if err != nil {
				t.Fatalf("DecisionByTurn: %v", err)
			}
			if err := f.activity.ApplyRouteActions(ctx, loaded); err != nil {
				t.Fatalf("replay ApplyRouteActions: %v", err)
			}
			if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
				t.Fatalf("WaitActivityTurnsIdle replay: %v", err)
			}
			if err := f.svc.WaitRunflowIdle(ctx, f.rootID, "task-1"); err != nil {
				t.Fatalf("WaitRunflowIdle replay: %v", err)
			}
		}
		replay()
		// 模拟副作用已发生但账本回执丢失：账本停在 recorded，重投前必须先对账。
		if _, err := f.store.db.ExecContext(ctx, `UPDATE router_reply_ledger SET state=? WHERE kind=? AND scope_key=?`, RouterReplyStateRecorded, string(RouterActionMessageAgent), "task-1"); err != nil {
			t.Fatalf("reset ledger receipt: %v", err)
		}
		replay()
		replies, err = ledger.Replies(ctx, f.rootID, "task-1")
		if err != nil || len(replies) != 2 {
			t.Fatalf("Replies after reconcile = %+v err=%v, want two rows", replies, err)
		}
		for _, rec := range replies {
			if rec.Kind == string(RouterActionMessageAgent) && rec.State != RouterReplyStateApplied {
				t.Fatalf("tool action after reconcile = %+v, want applied from durable launch evidence", rec)
			}
		}
		if f.nodeRunner.runCalls != 1 {
			t.Fatalf("workflow executor runs after replays = %d, want still one", f.nodeRunner.runCalls)
		}
		if runs := f.runs(t); len(runs) != 1 {
			t.Fatalf("runs after replays = %d, want still one", len(runs))
		}
		replies, err = ledger.Replies(ctx, f.rootID, "task-1")
		if err != nil || len(replies) != 2 {
			t.Fatalf("Replies after replays = %+v err=%v, want unchanged two rows", replies, err)
		}
		pending, err = ledger.PendingUserInputs(ctx, f.rootID, "task-1")
		if err != nil || len(pending) != 1 {
			t.Fatalf("PendingUserInputs after replays = %+v err=%v, want only correction pending", pending, err)
		}
		if pending[0].MessageID != corrMsg.ID || pending[0].State != "pending" || pending[0].Body != correction {
			t.Fatalf("correction pending = %+v, want visible pending instruction %q", pending[0], correction)
		}
		if strings.TrimSpace(pending[0].Body) == "" {
			t.Fatal("correction body disappeared")
		}
	})

	t.Run("existing_reply_not_supplemented", func(t *testing.T) {
		ctx := context.Background()
		f := newRouteFixture(t, RouterModeRoute)
		f.svc.SetRouterAgent(&failingRouterAgent{
			calls: []scriptedRouterCall{
				{tool: "router_start_runflow", args: map[string]any{"body": "开始处理"}},
				{tool: "router_message_user", args: map[string]any{"body": "已有显式答复"}},
			},
			cause: wrappedDeadline(),
		})
		const raw = "请处理并回复我"
		msg, _, err := f.activity.PostTaskMessage(ctx, TaskMessageInput{
			RootID: f.rootID, TaskID: "task-1", Body: raw,
			Source: "desktop", Origin: "user_input", Timeline: "task-1", ReplyID: "seed-228-explicit",
		})
		if err != nil {
			t.Fatalf("PostTaskMessage: %v", err)
		}
		decision := f.waitDecision(t, RouterDecisionApplied)
		var explicitSay, agentAction bool
		for _, action := range decision.Actions {
			switch action.Kind {
			case RouterActionSay:
				if action.Synthetic || action.Body != "已有显式答复" {
					t.Fatalf("explicit say mutated: %+v", action)
				}
				explicitSay = true
			case RouterActionMessageAgent:
				agentAction = true
			}
		}
		if len(decision.Actions) != 2 || !explicitSay || !agentAction {
			t.Fatalf("salvaged actions = %+v, want tool action + original explicit reply, no supplement", decision.Actions)
		}
		ledger := routerReplyLedgerForDB(f.store.db)
		replies, err := ledger.Replies(ctx, f.rootID, "task-1")
		if err != nil || len(replies) != 2 {
			t.Fatalf("Replies = %+v err=%v, want tool + explicit say only", replies, err)
		}
		var sayID string
		for _, rec := range replies {
			if rec.Kind == string(RouterActionSay) {
				sayID = rec.ReplyID
				if rec.State != RouterReplyStateProjected || rec.Body != "已有显式答复" {
					t.Fatalf("explicit say row = %+v", rec)
				}
			}
		}
		var state, answered string
		if err := f.store.db.QueryRowContext(ctx, `
SELECT state, answered_reply_id FROM router_pending_user_inputs
WHERE root_id=? AND scope_key=? AND message_id=?`, f.rootID, "task-1", msg.ID).Scan(&state, &answered); err != nil {
			t.Fatalf("query pending: %v", err)
		}
		if state != "answered" || answered != sayID {
			t.Fatalf("pending state=%q answered=%q, want answered by explicit say %q", state, answered, sayID)
		}
	})

	t.Run("explicit_same_text_new_reply", func(t *testing.T) {
		ctx := context.Background()
		f := newRouteFixture(t, RouterModeRoute)
		ledger := routerReplyLedgerForDB(f.store.db)
		applySay := func(msgID, seed, decisionID string) string {
			t.Helper()
			body := "问题-" + msgID
			RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{
				MessageID: msgID, RootID: f.rootID, TaskID: "task-1",
				ContextKey: ProjectTaskContextKey("task-1"), TurnID: "msg:" + msgID,
				ReplyID: seed, Source: "desktop", Origin: "user_input", Timeline: "task-1", RawBody: body,
			})
			RecordRouterPendingInputForTask(ctx, f.store.db, f.rootID, "task-1", msgID, "desktop", body)
			brief := &SituationBrief{
				Task: RouterBriefTask{ID: "task-1", RootID: f.rootID, Name: "任务", Status: StatusRunning},
				Trigger: RouterBriefTrigger{
					Kind: RouterTriggerUserMessage, Ref: msgID,
					UserMessage: &RouterBriefUserMessage{ID: msgID, Body: body},
				},
			}
			collector := newRouterTurnCollector(RouterConfig{})
			configureRouterTurnScopeFromBrief(collector, brief, false)
			env := &routerToolEnv{store: f.store, brief: brief, collector: collector}
			if _, err := env.sayTool().Handler(ctx, json.RawMessage(`{"body":"完全相同的答复"}`)); err != nil {
				t.Fatalf("say handler: %v", err)
			}
			rawBrief, err := json.Marshal(brief)
			if err != nil {
				t.Fatal(err)
			}
			decision := &RouterDecision{
				ID: decisionID, TaskID: "task-1", RootID: f.rootID,
				UserMessage: &RouterUserMessage{ID: msgID, Body: body},
				TriggerKind: RouterTriggerUserMessage, TriggerRef: msgID, TurnID: "msg:" + msgID,
				BriefJSON: string(rawBrief), Actions: collector.snapshot(), Status: RouterDecisionApplying,
			}
			store := NewRouterStore(f.store.db)
			if err := store.InsertDecision(ctx, decision); err != nil {
				t.Fatalf("InsertDecision: %v", err)
			}
			if err := store.UpdateDecisionResult(ctx, decision.ID, decision.Status, decision.Actions, decision.RouterSessionKey, decision.Agreement, decision.Error, decision.LatencyMS, decision.PromptTokens, decision.CompletionTokens); err != nil {
				t.Fatalf("UpdateDecisionResult: %v", err)
			}
			if err := f.activity.ApplyRouteActions(ctx, decision); err != nil {
				t.Fatalf("ApplyRouteActions: %v", err)
			}
			replies, err := ledger.Replies(ctx, f.rootID, "task-1")
			if err != nil {
				t.Fatalf("Replies: %v", err)
			}
			for _, rec := range replies {
				if rec.MessageID == msgID && rec.Kind == string(RouterActionSay) {
					return rec.ReplyID
				}
			}
			t.Fatalf("no say row for %s in %+v", msgID, replies)
			return ""
		}
		id1 := applySay("msg-same-1", "seed-same-1", "rdec-lc228-same-1")
		id2 := applySay("msg-same-2", "seed-same-2", "rdec-lc228-same-2")
		if id1 == id2 || id1 == "" || id2 == "" {
			t.Fatalf("same-text new replies ids = %q, %q; want distinct stable ids", id1, id2)
		}
		// 同一决策重投不新增：同号去重仍然生效。
		if _, err := f.store.db.ExecContext(ctx, `UPDATE router_decisions SET status=?,applied_seq=0 WHERE id=?`, RouterDecisionApplying, "rdec-lc228-same-1"); err != nil {
			t.Fatal(err)
		}
		loaded, err := NewRouterStore(f.store.db).DecisionByTurn(ctx, "task-1", "msg:msg-same-1")
		if err != nil {
			t.Fatalf("DecisionByTurn: %v", err)
		}
		if err := f.activity.ApplyRouteActions(ctx, loaded); err != nil {
			t.Fatalf("replay ApplyRouteActions: %v", err)
		}
		replies, err := ledger.Replies(ctx, f.rootID, "task-1")
		if err != nil || len(replies) != 2 {
			t.Fatalf("Replies after replay = %+v err=%v, want exactly two same-text rows", replies, err)
		}
		for _, rec := range replies {
			if rec.State != RouterReplyStateProjected || rec.Body != "完全相同的答复" {
				t.Fatalf("same-text reply = %+v, want projected explicit reply", rec)
			}
			var state, answered string
			if err := f.store.db.QueryRowContext(ctx, `
SELECT state, answered_reply_id FROM router_pending_user_inputs
WHERE root_id=? AND scope_key=? AND message_id=?`, f.rootID, "task-1", rec.MessageID).Scan(&state, &answered); err != nil {
				t.Fatalf("query pending %s: %v", rec.MessageID, err)
			}
			if state != "answered" || answered != rec.ReplyID {
				t.Fatalf("pending %s state=%q answered=%q, want %q", rec.MessageID, state, answered, rec.ReplyID)
			}
		}
	})

	t.Run("silent_timeout_remains_silent", func(t *testing.T) {
		rs := &RouterService{}
		actions := rs.supplementTimeoutReplyActions(context.Background(), nil, &SituationBrief{}, []RouterAction{{Kind: RouterActionSilent}})
		if len(actions) != 1 || actions[0].Kind != RouterActionSilent {
			t.Fatalf("silent action lost exclusivity: %+v", actions)
		}
	})
	t.Run("event_silent_keeps_user_pending", func(t *testing.T) {
		ctx := context.Background()
		f := newRouteFixture(t, RouterModeRoute)
		ledger := routerReplyLedgerForDB(f.store.db)
		const msgID, body = "msg-open-228", "这个用户问题还没答"
		RecordRouterPendingInputForTask(ctx, f.store.db, f.rootID, "task-1", msgID, "desktop", body)
		brief := &SituationBrief{
			Task:    RouterBriefTask{ID: "task-1", RootID: f.rootID, Name: "任务", Status: StatusRunning},
			Trigger: RouterBriefTrigger{Kind: RouterTriggerTurnSettled, Ref: "evt-228"},
			Event:   &RouterBriefEvent{ID: "evt-228", Kind: "turn_settled", RunID: "run-228", TurnID: "turn-228"},
		}
		collector := newRouterTurnCollector(RouterConfig{})
		configureRouterTurnScopeFromBrief(collector, brief, false)
		env := &routerToolEnv{store: f.store, brief: brief, collector: collector}
		if _, err := env.record(RouterAction{Kind: RouterActionSilent, Reason: "事件静默", Synthetic: true}); err != nil {
			t.Fatalf("record silent: %v", err)
		}
		rawBrief, _ := json.Marshal(brief)
		decision := &RouterDecision{
			ID: "rdec-lc228-event", TaskID: "task-1", RootID: f.rootID,
			TriggerKind: RouterTriggerRunSettled, TriggerRef: "evt-228", TurnID: "evt:228",
			BriefJSON: string(rawBrief), Actions: collector.snapshot(), Status: RouterDecisionApplying,
		}
		store := NewRouterStore(f.store.db)
		if err := store.InsertDecision(ctx, decision); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
		if err := store.UpdateDecisionResult(ctx, decision.ID, decision.Status, decision.Actions, decision.RouterSessionKey, decision.Agreement, decision.Error, decision.LatencyMS, decision.PromptTokens, decision.CompletionTokens); err != nil {
			t.Fatalf("UpdateDecisionResult: %v", err)
		}
		if err := f.activity.ApplyRouteActions(ctx, decision); err != nil {
			t.Fatalf("ApplyRouteActions: %v", err)
		}
		pending, err := ledger.PendingUserInputs(ctx, f.rootID, "task-1")
		if err != nil || len(pending) != 1 || pending[0].MessageID != msgID || pending[0].Body != body {
			t.Fatalf("pending after event silent = %+v err=%v, want user question untouched", pending, err)
		}
	})

	t.Run("approval_not_skipped_or_marked_applied", func(t *testing.T) {
		ctx := context.Background()
		f := newRouteFixture(t, RouterModeRoute)
		approvals := &recordingKanbanApprovalCreator{}
		f.activity.SetApprovalCreator(approvals)
		ledger := routerReplyLedgerForDB(f.store.db)
		const msgID, body = "msg-approval-228", "请收尾 worktree"
		RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{
			MessageID: msgID, RootID: f.rootID, TaskID: "task-1",
			ContextKey: ProjectTaskContextKey("task-1"), TurnID: "msg:" + msgID,
			ReplyID: "seed-approval", Source: "desktop", Origin: "user_input", Timeline: "task-1", RawBody: body,
		})
		RecordRouterPendingInputForTask(ctx, f.store.db, f.rootID, "task-1", msgID, "desktop", body)
		brief := &SituationBrief{
			Task: RouterBriefTask{ID: "task-1", RootID: f.rootID, Name: "任务", Status: StatusRunning},
			Trigger: RouterBriefTrigger{
				Kind: RouterTriggerUserMessage, Ref: msgID,
				UserMessage: &RouterBriefUserMessage{ID: msgID, Body: body},
			},
		}
		scope, ok := routerReplyScopeForBrief(brief)
		if !ok {
			t.Fatalf("scope invalid for %+v", brief)
		}
		action := RouterAction{Seq: 0, Kind: RouterActionFinishWorktree, FinishMode: "teardown", Body: "收尾 worktree"}
		if _, _, err := ledger.RecordReply(ctx, timeoutSupplementRecord(scope, action)); err != nil {
			t.Fatalf("RecordReply approval: %v", err)
		}
		rawBrief, _ := json.Marshal(brief)
		decision := &RouterDecision{
			ID: "rdec-lc228-approval", TaskID: "task-1", RootID: f.rootID,
			UserMessage: &RouterUserMessage{ID: msgID, Body: body},
			TriggerKind: RouterTriggerUserMessage, TriggerRef: msgID, TurnID: "msg:" + msgID,
			BriefJSON: string(rawBrief), Actions: []RouterAction{action}, Status: RouterDecisionApplying,
		}
		store := NewRouterStore(f.store.db)
		if err := store.InsertDecision(ctx, decision); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
		if err := store.UpdateDecisionResult(ctx, decision.ID, decision.Status, decision.Actions, decision.RouterSessionKey, decision.Agreement, decision.Error, decision.LatencyMS, decision.PromptTokens, decision.CompletionTokens); err != nil {
			t.Fatalf("UpdateDecisionResult: %v", err)
		}
		if err := f.activity.ApplyRouteActions(ctx, decision); err != nil {
			t.Fatalf("ApplyRouteActions approval: %v", err)
		}
		if len(approvals.requests) != 1 || approvals.requests[0].ActionKind == "" {
			t.Fatalf("approval requests = %+v, want one approval request", approvals.requests)
		}
		rec, found, err := ledger.FindReply(ctx, f.rootID, "task-1", RouterReplyIDForAction(scope, action))
		if err != nil || !found {
			t.Fatalf("FindReply = %+v found=%v err=%v", rec, found, err)
		}
		if rec.State != RouterReplyStateRecorded {
			t.Fatalf("approval ledger state = %q, want recorded (not applied before approval)", rec.State)
		}
	})
}
