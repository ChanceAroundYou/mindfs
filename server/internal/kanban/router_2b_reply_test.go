package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestLCRouter228ReplyLedger 覆盖回复标识去重（同次显式发送只投影一次、同文
// 新回复保留）、动作 applied 不重派，以及用户/事件/修复回合分开记账。
func TestLCRouter228ReplyLedger(t *testing.T) {
	t.Run("reply_identity_and_projection", func(t *testing.T) {
		ctx := context.Background()
		svc, root := newTestService(t, &fakeRunner{})
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		ledger := NewRouterReplyLedger(store.db)
		action := RouterAction{Kind: RouterActionSay, Body: "完全相同的答复正文"}
		scope1 := routerReplyScope{RootID: root.ID, ScopeKey: "task-1", TurnID: "msg:m1", TurnKind: RouterReplyTurnUser, MessageID: "m1", ReplyID: "seed-1"}
		id1 := RouterReplyIDForAction(scope1, action)
		if id1 != RouterReplyIDForAction(scope1, action) || !strings.HasPrefix(id1, "rpl_") {
			t.Fatalf("reply id not stable: %q", id1)
		}
		rec, created, err := ledger.RecordReply(ctx, RouterReplyRecord{
			RootID: scope1.RootID, ScopeKey: scope1.ScopeKey, ReplyID: id1,
			TurnID: scope1.TurnID, TurnKind: scope1.TurnKind, MessageID: scope1.MessageID,
			Source: "desktop", Kind: string(action.Kind), Body: action.Body,
		})
		if err != nil || !created || rec.ReplyID != id1 {
			t.Fatalf("RecordReply first = %+v created=%v err=%v", rec, created, err)
		}
		dupe, created, err := ledger.RecordReply(ctx, RouterReplyRecord{
			RootID: scope1.RootID, ScopeKey: scope1.ScopeKey, ReplyID: id1,
			TurnID: scope1.TurnID, TurnKind: scope1.TurnKind,
			Kind: string(action.Kind), Body: action.Body,
		})
		if err != nil || created || dupe.ReplyID != id1 {
			t.Fatalf("RecordReply duplicate = %+v created=%v err=%v", dupe, created, err)
		}
		projected, err := ledger.ProjectReply(ctx, scope1.RootID, scope1.ScopeKey, id1)
		if err != nil || !projected {
			t.Fatalf("ProjectReply first = %v err=%v, want true", projected, err)
		}
		projectedAgain, err := ledger.ProjectReply(ctx, scope1.RootID, scope1.ScopeKey, id1)
		if err != nil || projectedAgain {
			t.Fatalf("ProjectReply duplicate = %v err=%v, want false", projectedAgain, err)
		}
		// 同文新回复：新消息/显式 reply 标识 => 新 reply ID => 新行、再次可投影。
		scope2 := scope1
		scope2.TurnID, scope2.MessageID, scope2.ReplyID = "msg:m2", "m2", "seed-2"
		id2 := RouterReplyIDForAction(scope2, action)
		if id2 == id1 {
			t.Fatalf("same body new reply reused id %q", id2)
		}
		if _, created, err := ledger.RecordReply(ctx, RouterReplyRecord{
			RootID: scope2.RootID, ScopeKey: scope2.ScopeKey, ReplyID: id2,
			TurnID: scope2.TurnID, TurnKind: scope2.TurnKind, Kind: string(action.Kind), Body: action.Body,
		}); err != nil || !created {
			t.Fatalf("RecordReply new reply created=%v err=%v", created, err)
		}
		if projected, err := ledger.ProjectReply(ctx, scope2.RootID, scope2.ScopeKey, id2); err != nil || !projected {
			t.Fatalf("ProjectReply same-text new reply = %v err=%v, want true", projected, err)
		}
		replies, err := ledger.Replies(ctx, root.ID, scope1.ScopeKey)
		if err != nil || len(replies) != 2 {
			t.Fatalf("Replies = %+v err=%v, want 2 same-body rows", replies, err)
		}
		// applied 状态不回退：已产生副作用的动作重复 Project 不再投影。
		biz := RouterAction{Kind: RouterActionMessageAgent, NodeID: "worker-merge", Body: "合并分支", Summary: "合并分支"}
		id3 := RouterReplyIDForAction(scope1, biz)
		if _, _, err := ledger.RecordReply(ctx, RouterReplyRecord{
			RootID: scope1.RootID, ScopeKey: scope1.ScopeKey, ReplyID: id3,
			TurnID: scope1.TurnID, TurnKind: scope1.TurnKind, Kind: string(biz.Kind), Body: biz.Body,
		}); err != nil {
			t.Fatalf("RecordReply biz: %v", err)
		}
		if applied, err := ledger.MarkReplyApplied(ctx, scope1.RootID, scope1.ScopeKey, id3); err != nil || !applied {
			t.Fatalf("MarkReplyApplied = %v err=%v", applied, err)
		}
		if projected, err := ledger.ProjectReply(ctx, scope1.RootID, scope1.ScopeKey, id3); err != nil || projected {
			t.Fatalf("ProjectReply after applied = %v err=%v, want false", projected, err)
		}
		if applied, err := ledger.ReplyApplied(ctx, scope1.RootID, scope1.ScopeKey, id3); err != nil || !applied {
			t.Fatalf("ReplyApplied = %v err=%v, want true", applied, err)
		}
		if again, err := ledger.MarkReplyApplied(ctx, scope1.RootID, scope1.ScopeKey, id3); err != nil || again {
			t.Fatalf("MarkReplyApplied duplicate = %v err=%v, want false", again, err)
		}
	})

	t.Run("collector_separates_user_event_repair", func(t *testing.T) {

		ctx := context.Background()
		svc, root := newTestService(t, &fakeRunner{})
		store, err := svc.taskStore(root.ID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		ledger := routerReplyLedgerForDB(store.db)
		const scopeKey = "task-2b-kind"
		if _, err := store.CreateTask(ctx, Task{ID: scopeKey, RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "ev-2b-kind", TaskID: scopeKey, Type: "created"}); err != nil {
			t.Fatalf("CreateTask kind fixture: %v", err)
		}
		activitySvc, err := svc.ActivityServiceForRoot(root.ID)
		if err != nil {
			t.Fatalf("ActivityServiceForRoot: %v", err)
		}
		applyKindDebug := func(decisionID, turnID string, brief *SituationBrief, msg *RouterUserMessage, trigger RouterTriggerKind, actions []RouterAction) {
			t.Helper()
			applyReplyTestDecision(t, ctx, store, activitySvc, root.ID, scopeKey, decisionID, brief, msg, trigger, turnID, actions)
		}
		if err := ledger.RecordPendingUserInput(ctx, root.ID, scopeKey, "msg-u1", "desktop", "用户问题原文"); err != nil {
			t.Fatalf("RecordPendingUserInput: %v", err)
		}
		brief := &SituationBrief{
			Task: RouterBriefTask{ID: scopeKey, RootID: root.ID, Name: "任务", Status: StatusRunning},
			Trigger: RouterBriefTrigger{
				Kind: RouterTriggerUserMessage, Ref: "msg-u1",
				UserMessage: &RouterBriefUserMessage{ID: "msg-u1", Body: "用户问题原文"},
			},
		}
		eventBrief := &SituationBrief{
			Task:    RouterBriefTask{ID: scopeKey, RootID: root.ID, Name: "任务", Status: StatusRunning},
			Trigger: RouterBriefTrigger{Kind: RouterTriggerTurnSettled, Ref: "evt-1"},
			Event:   &RouterBriefEvent{ID: "evt-1", Kind: "turn_settled", RunID: "run-1", TurnID: "turn-1"},
		}

		// 事件回合：同一句答复仍是 event 行；空输出静默且不覆盖待答用户输入。
		evCollector := newRouterTurnCollector(RouterConfig{})
		evScope := configureRouterTurnScopeFromBrief(evCollector, eventBrief, false)
		if evScope.TurnKind != RouterReplyTurnEvent || evScope.TurnID != "event:evt-1" {
			t.Fatalf("event scope = %+v", evScope)
		}
		silent, synthetic, err := synthesizeTurnActions(nil, "", RouterReplyTurnEvent)
		if err != nil || !synthetic || len(silent) != 1 || silent[0].Kind != RouterActionSilent || !silent[0].Synthetic {
			t.Fatalf("event empty output = %+v synthetic=%v err=%v, want one synthetic silent", silent, synthetic, err)
		}
		evEnv := &routerToolEnv{store: store, brief: eventBrief, collector: evCollector}
		if _, err := evEnv.record(RouterAction{Kind: RouterActionSay, Body: "同一句答复", Purpose: "chat"}); err != nil {
			t.Fatalf("event record: %v", err)
		}
		// 同一次显式发送的重复投影：同 reply_id 只保留一行。
		if _, err := evEnv.record(RouterAction{Kind: RouterActionSay, Body: "同一句答复", Purpose: "chat"}); err != nil {
			t.Fatalf("event duplicate record: %v", err)
		}
		eventReplies, err := ledger.Replies(ctx, root.ID, scopeKey)
		if err != nil || len(eventReplies) != 1 || eventReplies[0].TurnKind != RouterReplyTurnEvent {
			t.Fatalf("event replies = %+v err=%v", eventReplies, err)
		}
		if eventReplies[0].State != RouterReplyStateRecorded {
			t.Fatalf("event reply state after record = %q, want recorded until applied", eventReplies[0].State)
		}
		pending, err := ledger.PendingUserInputs(ctx, root.ID, scopeKey)
		if err != nil || len(pending) != 1 || pending[0].State != "pending" || pending[0].Body != "用户问题原文" {
			t.Fatalf("pending after event = %+v err=%v, want untouched user question", pending, err)
		}

		// 用户回合：同文新答复形成新行，并标记待答用户输入已回答。
		userCollector := newRouterTurnCollector(RouterConfig{})
		userMeta := RouterTurnMessageMeta{
			MessageID: "msg-u1", RootID: root.ID, TaskID: scopeKey,
			TurnID: "msg:msg-u1", ReplyID: "reply-user-1", Source: "desktop",
		}
		RegisterRouterTurnMessageMeta(userMeta)
		userScope := configureRouterTurnScopeFromBrief(userCollector, brief, false)
		if userScope.TurnKind != RouterReplyTurnUser || userScope.TurnID != "msg:msg-u1" {
			t.Fatalf("user scope = %+v", userScope)
		}
		if _, _, err := synthesizeActions(nil, ""); !errors.Is(err, errRouterEmptyDecision) {
			t.Fatalf("user empty output error = %v, want errRouterEmptyDecision", err)
		}
		userEnv := &routerToolEnv{store: store, brief: brief, collector: userCollector}
		if _, err := userEnv.record(RouterAction{Kind: RouterActionSay, Body: "同一句答复", Purpose: "chat"}); err != nil {
			t.Fatalf("user record: %v", err)
		}
		replies, err := ledger.Replies(ctx, root.ID, scopeKey)
		if err != nil || len(replies) != 2 {
			t.Fatalf("replies after user record = %+v err=%v, want event+user", replies, err)
		}
		var gotEvent, gotUserRecorded bool
		for _, rec := range replies {
			if rec.Body != "同一句答复" {
				t.Fatalf("reply body = %q", rec.Body)
			}
			if rec.TurnKind == RouterReplyTurnEvent {
				gotEvent = true
			}
			if rec.TurnKind == RouterReplyTurnUser {
				gotUserRecorded = rec.State == RouterReplyStateRecorded && rec.MessageID == "msg-u1"
			}
		}
		if !gotEvent || !gotUserRecorded {
			t.Fatalf("turn kinds after record = %+v, want event and recorded user same-body replies", replies)
		}
		pending, err = ledger.PendingUserInputs(ctx, root.ID, scopeKey)
		if err != nil || len(pending) != 1 || pending[0].State != "pending" {
			t.Fatalf("pending after user record = %+v err=%v, want still pending until applied", pending, err)
		}
		applyKindDebug("rdec-2b-kind-user", "", brief, &RouterUserMessage{ID: "msg-u1", Body: "用户问题原文"}, RouterTriggerUserMessage, userCollector.snapshot())
		replies, err = ledger.Replies(ctx, root.ID, scopeKey)
		if err != nil || len(replies) != 2 {
			t.Fatalf("replies after user apply = %+v err=%v", replies, err)
		}
		var gotUserProjected bool
		for _, rec := range replies {
			if rec.TurnKind == RouterReplyTurnUser && rec.State == RouterReplyStateProjected && rec.MessageID == "msg-u1" {
				gotUserProjected = true
			}
		}
		if !gotUserProjected {
			t.Fatalf("replies after user apply = %+v, want projected user reply", replies)
		}
		pending, err = ledger.PendingUserInputs(ctx, root.ID, scopeKey)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending after user apply = %+v err=%v, want answered", pending, err)
		}

		// 修复回合：修复入口显式绑定原始 brief 并标 repair；
		// 修复回合空输出仍是错误，不能靠静默吞掉未处理要求。
		repairCollector := newRouterTurnCollector(RouterConfig{})
		configureRouterTurnScopeFromBrief(repairCollector, brief, true)
		repairEnv := &routerToolEnv{store: store, brief: brief, collector: repairCollector}
		if _, err := repairEnv.record(RouterAction{Kind: RouterActionSay, Body: "修复补答", Purpose: "chat"}); err != nil {
			t.Fatalf("repair record: %v", err)
		}
		repairScope, ok := repairCollector.replyScopeValue()
		if !ok || repairScope.TurnKind != RouterReplyTurnRepair || !strings.HasSuffix(repairScope.TurnID, ":repair") {
			t.Fatalf("repair scope = %+v ok=%v", repairScope, ok)
		}
		if _, _, err := synthesizeActions(nil, ""); !errors.Is(err, errRouterEmptyDecision) {
			t.Fatalf("repair empty output error = %v, want errRouterEmptyDecision", err)
		}
		replies, err = ledger.Replies(ctx, root.ID, scopeKey)
		if err != nil || len(replies) != 3 {
			t.Fatalf("replies after repair record = %+v err=%v, want 3", replies, err)
		}
		var gotRepairRecorded bool
		for _, rec := range replies {
			if rec.TurnKind == RouterReplyTurnRepair && rec.Body == "修复补答" && rec.State == RouterReplyStateRecorded {
				gotRepairRecorded = true
			}
		}
		if !gotRepairRecorded {
			t.Fatalf("ledger missing recorded repair reply before apply: %+v", replies)
		}
		applyKindDebug("rdec-2b-kind-repair", "msg:msg-u1:repair", brief, &RouterUserMessage{ID: "msg-u1", Body: "用户问题原文"}, RouterTriggerUserMessage, repairCollector.snapshot())
		replies, err = ledger.Replies(ctx, root.ID, scopeKey)
		if err != nil || len(replies) != 3 {
			t.Fatalf("replies after repair apply = %+v err=%v, want 3", replies, err)
		}
		var gotRepair bool
		for _, rec := range replies {
			if rec.TurnKind == RouterReplyTurnRepair && rec.Body == "修复补答" && rec.State == RouterReplyStateProjected {
				gotRepair = true
			}
		}
		if !gotRepair {
			t.Fatalf("ledger missing projected repair reply after apply: %+v", replies)
		}
	})
}

// TestLCRouter228Replay 隔离合成 #228：工具成功而回复超时只补缺项；用户纠偏夹在
// 两次超时和重投之间，原文可见、未处理指示保留、已合并不再派合并、删除仍需审批；
// 事件静默不得覆盖用户问题。
func TestLCRouter228Replay(t *testing.T) {

	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	const taskID = "task-228"
	if _, err := store.CreateTask(ctx, Task{ID: taskID, RootID: root.ID, Status: StatusPending}, TaskEvent{ID: "ev-228", TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	rawFirst := "  把分支合并，然后删除 worktree  \n"
	msg1, _, err := activity.PostTaskMessage(ctx, TaskMessageInput{
		RootID: root.ID, TaskID: taskID, Body: rawFirst, Defer: true,
		Source: "desktop", Origin: "user_input", Timeline: taskID, ReplyID: "seed-228-1",
	})
	if err != nil {
		t.Fatalf("PostTaskMessage msg1: %v", err)
	}
	RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{
		MessageID: msg1.ID, RootID: root.ID, TaskID: taskID, ContextKey: ProjectTaskContextKey(taskID),
		TurnID: "msg:" + msg1.ID, ReplyID: "seed-228-1", Source: "desktop",
		Origin: "user_input", Timeline: taskID, RawBody: rawFirst,
	})
	RecordRouterPendingInputForTask(ctx, store.db, root.ID, taskID, msg1.ID, "desktop", rawFirst)
	meta1, ok := LookupRouterTurnMessageMeta(msg1.ID)
	if !ok || meta1.RawBody != rawFirst {
		t.Fatalf("meta1 = %+v ok=%v, want full raw body", meta1, ok)
	}
	makeBrief := func(id string, event *RouterBriefEvent) *SituationBrief {
		b := &SituationBrief{
			Task: RouterBriefTask{ID: taskID, RootID: root.ID, Name: "228 合成", Status: StatusRunning},
			Trigger: RouterBriefTrigger{
				Kind: RouterTriggerUserMessage, Ref: id,
				UserMessage: &RouterBriefUserMessage{ID: id, Body: "brief 摘要可能截断"},
			},
		}
		if event != nil {
			b.Trigger.Kind = RouterTriggerTurnSettled
			b.Trigger.Ref = event.ID
			b.Trigger.UserMessage = nil
			b.Event = event
		}
		return b
	}
	applyDirect := func(decisionID string, brief *SituationBrief, msg *RouterUserMessage, trigger RouterTriggerKind, turnID string, actions []RouterAction) {
		t.Helper()
		applyReplyTestDecision(t, ctx, store, activity, root.ID, taskID, decisionID, brief, msg, trigger, turnID, actions)
	}
	brief1 := makeBrief(msg1.ID, nil)
	c1 := newRouterTurnCollector(RouterConfig{})
	prompt1 := routerTurnMessageAt(brief1, true, time.Now())
	parsed1, err := ParseRouterPromptEnvelope(prompt1)
	if err != nil || parsed1.RawInput != rawFirst {
		t.Fatalf("prompt1 raw = %q err=%v, want %q", parsed1.RawInput, err, rawFirst)
	}
	// 第一轮：工具成功（合并动作）但没有用户答复，随后生成回复超时。
	mergeAction := RouterAction{Kind: RouterActionMessageAgent, NodeID: "worker-merge", Body: "合并分支", Summary: "合并分支"}
	env1 := &routerToolEnv{store: store, brief: brief1, collector: c1}
	if _, err := env1.record(mergeAction); err != nil {
		t.Fatalf("record merge: %v", err)
	}
	actionsAfterTool := c1.snapshot()
	if len(actionsAfterTool) != 1 || actionsAfterTool[0].Kind != RouterActionMessageAgent {
		t.Fatalf("actions after tool = %+v", actionsAfterTool)
	}
	ledger := routerReplyLedgerForDB(store.db)
	replies, err := ledger.Replies(ctx, root.ID, taskID)
	if err != nil || len(replies) != 1 || replies[0].Kind != string(RouterActionMessageAgent) {
		t.Fatalf("ledger after tool = %+v err=%v", replies, err)
	}
	mergeReplyID := replies[0].ReplyID
	applyDirect("rdec-228-merge", brief1, &RouterUserMessage{ID: msg1.ID, Body: rawFirst}, RouterTriggerUserMessage, "", actionsAfterTool)
	if applied, err := ledger.ReplyApplied(ctx, root.ID, taskID, mergeReplyID); err != nil || !applied {
		t.Fatalf("ReplyApplied merge after real apply = %v err=%v, want true", applied, err)
	}
	firstTimeout := SupplementTimeoutReply(actionsAfterTool, "已发起合并；若已合并，不重复合并")
	if len(firstTimeout) != 2 || firstTimeout[0].Kind != RouterActionMessageAgent || firstTimeout[1].Kind != RouterActionSay || !firstTimeout[1].Synthetic {
		t.Fatalf("first timeout supplement = %+v, want tool action + one synthetic say", firstTimeout)
	}
	if again := SupplementTimeoutReply(firstTimeout, "另一个补答"); len(again) != 2 {
		t.Fatalf("supplement duplicated reply: %+v", again)
	}

	// 用户纠偏在两次超时与重投之间到达：原文可见，两条未处理指示都保留。
	rawCorrection := "  纠偏：已经合并不用再合并，也先不要删除 worktree，保留现场  \n"
	msg2, _, err := activity.PostTaskMessage(ctx, TaskMessageInput{
		RootID: root.ID, TaskID: taskID, Body: rawCorrection, Defer: true,
		Source: "desktop", Origin: "user_input", Timeline: taskID, ReplyID: "seed-228-2",
	})
	if err != nil {
		t.Fatalf("PostTaskMessage msg2: %v", err)
	}
	RegisterRouterTurnMessageMeta(RouterTurnMessageMeta{
		MessageID: msg2.ID, RootID: root.ID, TaskID: taskID, ContextKey: ProjectTaskContextKey(taskID),
		TurnID: "msg:" + msg2.ID, ReplyID: "seed-228-2", Source: "desktop",
		Origin: "user_input", Timeline: taskID, RawBody: rawCorrection,
	})
	RecordRouterPendingInputForTask(ctx, store.db, root.ID, taskID, msg2.ID, "desktop", rawCorrection)
	meta2, ok := LookupRouterTurnMessageMeta(msg2.ID)
	if !ok || meta2.RawBody != rawCorrection {
		t.Fatalf("meta2 = %+v ok=%v, want full correction body", meta2, ok)
	}
	brief2 := makeBrief(msg2.ID, nil)
	c2 := newRouterTurnCollector(RouterConfig{})
	prompt2 := routerTurnMessageAt(brief2, true, time.Now())
	parsed2, err := ParseRouterPromptEnvelope(prompt2)
	if err != nil || parsed2.RawInput != rawCorrection {
		t.Fatalf("correction prompt raw = %q err=%v, want %q", parsed2.RawInput, err, rawCorrection)
	}
	pending, err := ledger.PendingUserInputs(ctx, root.ID, taskID)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending after correction = %+v err=%v, want both unprocessed user inputs retained", pending, err)
	}
	if pending[0].Body != rawFirst || pending[1].Body != rawCorrection {
		t.Fatalf("pending bodies = %q / %q", pending[0].Body, pending[1].Body)
	}

	// 重投第一轮：同一 reply_id 不新增记录；已 applied 的合并动作不再派发。
	replayActions := c1.snapshot()
	replayReplyID := RouterReplyIDForAction(must2BScope(t, c1), replayActions[0])
	if replayReplyID != mergeReplyID {
		t.Fatalf("replay reply id = %q, want stable %q", replayReplyID, mergeReplyID)
	}
	if _, created, err := ledger.RecordReply(ctx, RouterReplyRecord{
		RootID: root.ID, ScopeKey: taskID, ReplyID: replayReplyID,
		TurnID: "msg:" + msg1.ID, TurnKind: RouterReplyTurnUser, Kind: string(mergeAction.Kind), Body: mergeAction.Summary,
	}); err != nil || created {
		t.Fatalf("replay RecordReply created=%v err=%v, want duplicate", created, err)
	}
	if applied, err := ledger.ReplyApplied(ctx, root.ID, taskID, replayReplyID); err != nil || !applied {
		t.Fatalf("replay ReplyApplied = %v err=%v, want true (no re-merge)", applied, err)
	}
	secondTimeout := SupplementTimeoutReply(replayActions, "合并已完成；worktree 按纠偏保留")
	if len(secondTimeout) != 2 || countActions(secondTimeout, RouterActionMessageAgent) != 1 ||
		countActions(secondTimeout, RouterActionSay) != 1 {
		t.Fatalf("second timeout replay = %+v, want only one merge action + one missing reply", secondTimeout)
	}

	// 修复回合回答纠偏：只标记纠偏消息已回答，较早未处理指示仍保留。
	repairCollector := newRouterTurnCollector(RouterConfig{})
	configureRouterTurnScopeFromBrief(repairCollector, brief2, true)
	repairEnv := &routerToolEnv{store: store, brief: brief2, collector: repairCollector}
	if _, err := repairEnv.record(RouterAction{
		Kind: RouterActionSay, Body: "已合并不再合并；worktree 保留，后续删除或拆除仍需审批", Purpose: "chat",
	}); err != nil {
		t.Fatalf("repair answer correction: %v", err)
	}
	pending, err = ledger.PendingUserInputs(ctx, root.ID, taskID)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending after repair record = %+v err=%v, want both inputs untouched until apply", pending, err)
	}
	applyDirect("rdec-228-repair", brief2, &RouterUserMessage{ID: msg2.ID, Body: rawCorrection}, RouterTriggerUserMessage, "msg:"+msg2.ID+":repair", repairCollector.snapshot())
	pending, err = ledger.PendingUserInputs(ctx, root.ID, taskID)
	if err != nil || len(pending) != 1 || pending[0].MessageID != msg1.ID || pending[0].Body != rawFirst {
		t.Fatalf("pending after correction answer = %+v err=%v, want first instruction retained", pending, err)
	}

	// 事件回合静默：不制造空决策错误，不覆盖尚未答复的用户问题。
	eventBrief := makeBrief("", &RouterBriefEvent{ID: "evt-228", Kind: "turn_settled", RunID: "run-228", TurnID: "turn-228"})
	eventCollector := newRouterTurnCollector(RouterConfig{})
	configureRouterTurnScopeFromBrief(eventCollector, eventBrief, false)
	if silent, synthetic, err := synthesizeTurnActions(nil, "", RouterReplyTurnEvent); err != nil || !synthetic || len(silent) != 1 || silent[0].Kind != RouterActionSilent {
		t.Fatalf("event silent = %+v synthetic=%v err=%v", silent, synthetic, err)
	}
	eventEnv := &routerToolEnv{store: store, brief: eventBrief, collector: eventCollector}
	if _, err := eventEnv.record(RouterAction{Kind: RouterActionSilent, Reason: "事件静默", Synthetic: true}); err != nil {
		t.Fatalf("event record: %v", err)
	}
	applyDirect("rdec-228-event", eventBrief, nil, RouterTriggerRunSettled, "event:evt-228", eventCollector.snapshot())
	pending, err = ledger.PendingUserInputs(ctx, root.ID, taskID)
	if err != nil || len(pending) != 1 || pending[0].MessageID != msg1.ID {
		t.Fatalf("event silent covered pending user input: %+v err=%v", pending, err)
	}

	// 用户回合最终答复第一条指示：待答清空；事件与用户答复分属两条不同 turn_kind。
	answerCollector := newRouterTurnCollector(RouterConfig{})
	configureRouterTurnScopeFromBrief(answerCollector, brief1, false)
	answerEnv := &routerToolEnv{store: store, brief: brief1, collector: answerCollector}
	if _, err := answerEnv.record(RouterAction{Kind: RouterActionSay, Body: "合并完成，worktree 已按纠偏保留", Purpose: "chat"}); err != nil {
		t.Fatalf("answer first instruction: %v", err)
	}
	if pending, err = ledger.PendingUserInputs(ctx, root.ID, taskID); err != nil || len(pending) != 1 {
		t.Fatalf("pending after final answer record = %+v err=%v, want still pending until apply", pending, err)
	}
	applyDirect("rdec-228-answer", brief1, &RouterUserMessage{ID: msg1.ID, Body: rawFirst}, RouterTriggerUserMessage, "msg:"+msg1.ID+":final", answerCollector.snapshot())
	if pending, err = ledger.PendingUserInputs(ctx, root.ID, taskID); err != nil || len(pending) != 0 {
		t.Fatalf("pending after final answer apply = %+v err=%v, want empty", pending, err)
	}
	replies, err = ledger.Replies(ctx, root.ID, taskID)
	if err != nil {
		t.Fatalf("Replies: %v", err)
	}
	if countRepliesByKind(replies, RouterReplyTurnEvent) != 1 ||
		countRepliesByKind(replies, RouterReplyTurnUser) != 2 ||
		countRepliesByKind(replies, RouterReplyTurnRepair) != 1 {
		t.Fatalf("reply turn kinds = %+v, want 1 event + 2 user + 1 repair", replies)
	}

	// 删除/拆除仍走审批分类，重投和纠偏不会把它降级为可直接执行。
	for _, action := range []RouterAction{
		{Kind: RouterActionSessionMaintenance, MaintenanceAction: "purge_empty"},
		{Kind: RouterActionFinishWorktree, FinishMode: "teardown"},
	} {
		if !RouterActionNeedsApproval(action) {
			t.Fatalf("destructive action %+v no longer requires approval", action)
		}
	}
	if RouterActionNeedsApproval(RouterAction{Kind: RouterActionFinishWorktree, FinishMode: "begin"}) {
		t.Fatal("finish_worktree begin should not require approval")
	}
	_ = c2
	_ = time.Now
}
