package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func TestLCDirectIntervention(t *testing.T) {
	ctx := context.Background()
	t.Run("http_instruction_records_once_and_stop_uses_control_path", func(t *testing.T) {
		f := newLCDirectAPIFixture(t, kanban.StatusRunning, true)
		const body = "优先只做登录页"
		before, err := f.manager.Get(ctx, f.sess.Key, 0)
		if err != nil {
			t.Fatalf("Get before: %v", err)
		}
		beforeCount := userExchanges(before)
		rec := f.postMessage(f.sess.Key, lcSessionMessageBody(f.root.ID, body, map[string]string{
			"request_id": "req-http-1", "intervention_kind": kanban.DirectInterventionKindInstruction,
		}))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("instruction status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			RequestID         string `json:"request_id"`
			InterventionID    string `json:"intervention_id"`
			InterventionKind  string `json:"intervention_kind"`
			InterventionState string `json:"intervention_state"`
			InputVersion      int64  `json:"input_version"`
			Stopped           bool   `json:"stopped"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response %s: %v", rec.Body.String(), err)
		}
		if resp.InterventionID == "" || resp.InterventionKind != kanban.DirectInterventionKindInstruction ||
			resp.InterventionState != kanban.DirectInterventionStatePending || resp.InputVersion != 1 || resp.Stopped {
			t.Fatalf("response = %+v (%s)", resp, rec.Body.String())
		}
		f.waitTurn(t, "req-http-1")
		if _, err := f.manager.Get(ctx, f.sess.Key, 0); err != nil {
			t.Fatalf("Get after: %v", err)
		}
		after, _ := f.manager.Get(ctx, f.sess.Key, 0)
		afterCount := userExchanges(after)
		if afterCount != beforeCount+1 {
			t.Fatalf("user exchanges before=%d after=%d, want exactly one persisted worker turn",
				beforeCount, afterCount)
		}
		list := f.interventions(t)
		if len(list) != 1 {
			t.Fatalf("interventions = %+v, want 1", list)
		}
		got := list[0]
		if got.InterventionID != resp.InterventionID || got.UserID != "acct-1" ||
			got.Source != kanban.DirectInterventionSourceHTTP || got.TaskID != f.taskID ||
			got.SessionKey != f.sess.Key || got.RunflowNodeID != f.node.ID || got.NodeID != f.node.NodeID ||
			got.BindingVersion != f.node.BindingVersion || got.ExecutionGen != f.node.ExecutionGen ||
			got.Kind != kanban.DirectInterventionKindInstruction || got.BodyHash == "" {
			t.Fatalf("intervention = %+v, node = %+v", got, f.node)
		}
		refs, err := f.store.ProjectInterventions().ListRouterNotificationRefs(ctx, f.root.ID)
		if err != nil || len(refs) != 1 || refs[0].Notification.InterventionID != got.InterventionID ||
			strings.Contains(refs[0].NotificationJSON, body) {
			t.Fatalf("router refs = %+v err=%v", refs, err)
		}
		// 原文只落原会话一次，干预通知不带原文。
		lcAPIAssertNoBody(t, f.store, f.root.ID, body)

		// 明确停止走现有控制入口（假 canceller 记数），不把停止文本送给 Worker。
		stopBody := "立刻停止当前回合"
		stopRec := f.postMessage(f.sess.Key, lcSessionMessageBody(f.root.ID, stopBody, map[string]string{
			"request_id": "req-stop-1", "intervention_kind": kanban.DirectInterventionKindStop,
		}))
		if stopRec.Code != http.StatusAccepted {
			t.Fatalf("stop status=%d body=%s", stopRec.Code, stopRec.Body.String())
		}
		var stopResp struct {
			Stopped           bool   `json:"stopped"`
			Queued            bool   `json:"queued"`
			InterventionID    string `json:"intervention_id"`
			InterventionState string `json:"intervention_state"`
		}
		if err := json.Unmarshal(stopRec.Body.Bytes(), &stopResp); err != nil {
			t.Fatalf("decode stop %s: %v", stopRec.Body.String(), err)
		}
		if !stopResp.Stopped || stopResp.Queued || stopResp.InterventionID == "" ||
			stopResp.InterventionState != kanban.DirectInterventionStatePending {
			t.Fatalf("stop response = %+v (%s)", stopResp, stopRec.Body.String())
		}
		if f.canceller.count() != 1 {
			t.Fatalf("node canceller calls = %d, want 1", f.canceller.count())
		}
		// 相同停止重放不重复打断。
		replay := f.postMessage(f.sess.Key, lcSessionMessageBody(f.root.ID, stopBody, map[string]string{
			"request_id": "req-stop-1", "intervention_kind": kanban.DirectInterventionKindStop,
		}))
		if replay.Code != http.StatusAccepted || f.canceller.count() != 1 {
			t.Fatalf("stop replay status=%d calls=%d body=%s", replay.Code, f.canceller.count(), replay.Body.String())
		}
		stopList := f.interventions(t)
		if len(stopList) != 2 {
			t.Fatalf("interventions after stop = %+v", stopList)
		}
		stopped := stopList[1]
		if stopped.Kind != kanban.DirectInterventionKindStop || stopped.ControlState != kanban.DirectInterventionControlApplied {
			t.Fatalf("stop record = %+v", stopped)
		}
		final, _ := f.manager.Get(ctx, f.sess.Key, 0)
		if userExchanges(final) != afterCount {
			t.Fatalf("stop submitted a worker turn: user exchanges %d -> %d", afterCount, userExchanges(final))
		}
	})

	t.Run("http_consultation_keeps_delegation", func(t *testing.T) {
		f := newLCDirectAPIFixture(t, kanban.StatusPending, false)
		rec := f.postMessage(f.sess.Key, lcSessionMessageBody(f.root.ID, "现在跑到哪一步了？", map[string]string{
			"request_id": "req-consult-1", "intervention_kind": kanban.DirectInterventionKindConsultation,
		}))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("consultation status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			InterventionKind  string `json:"intervention_kind"`
			InterventionState string `json:"intervention_state"`
			InputVersion      int64  `json:"input_version"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s: %v", rec.Body.String(), err)
		}
		if resp.InterventionKind != kanban.DirectInterventionKindConsultation ||
			resp.InterventionState != kanban.DirectInterventionStateObserved || resp.InputVersion != 1 {
			t.Fatalf("consultation response = %+v", resp)
		}
		f.waitTurn(t, "req-consult-1")
		list := f.interventions(t)
		if len(list) != 1 || list[0].State != kanban.DirectInterventionStateObserved {
			t.Fatalf("consultation records = %+v", list)
		}
		task, err := f.store.GetTask(ctx, f.taskID)
		if err != nil || task.Status != kanban.StatusPending || task.MainSessionKey != f.sess.Key {
			t.Fatalf("consultation changed task delegation: %+v err=%v", task, err)
		}
		decision, err := f.store.ProjectInterventions().CheckAction(ctx, kanban.DirectInterventionAction{
			RootID: f.root.ID, TaskID: f.taskID, SessionKey: f.sess.Key,
		})
		if err != nil || !decision.Allowed {
			t.Fatalf("consultation created fence: %+v err=%v", decision, err)
		}
	})

	t.Run("managed_session_requires_authorized_user", func(t *testing.T) {
		f := newLCDirectAPIFixture(t, kanban.StatusRunning, true)
		f.app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "")
		rec := f.postMessage(f.sess.Key, lcSessionMessageBody(f.root.ID, "匿名干预", map[string]string{
			"request_id": "req-anon-1", "intervention_kind": kanban.DirectInterventionKindInstruction,
		}))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("anonymous status=%d body=%s", rec.Code, rec.Body.String())
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["code"] != "direct_intervention_user_required" {
			t.Fatalf("anonymous response = %v err=%v", got, err)
		}
		if len(f.interventions(t)) != 0 {
			t.Fatal("anonymous intervention was recorded")
		}
	})

	t.Run("websocket_shares_check_replay_and_stop", func(t *testing.T) {
		f := newLCDirectAPIFixture(t, kanban.StatusRunning, true)
		ws := &WSHandler{AppContext: f.app}
		payload := map[string]any{
			"root_id": f.root.ID, "session_key": f.sess.Key, "content": "WS 优先做登录页",
			"type": "chat", "agent": "claude", "intervention_kind": kanban.DirectInterventionKindInstruction,
		}
		ws.handleSessionMessage(ctx, nil, "", WSRequest{ID: "req-ws-1", Payload: payload})
		f.waitTurn(t, "req-ws-1")
		list := f.interventions(t)
		if len(list) != 1 {
			t.Fatalf("WS interventions = %+v", list)
		}
		got := list[0]
		if got.Source != kanban.DirectInterventionSourceWebSocket || got.UserID != "acct-1" ||
			got.TaskID != f.taskID || got.RunflowNodeID != f.node.ID || got.ExecutionGen != f.node.ExecutionGen {
			t.Fatalf("WS intervention = %+v, node=%+v", got, f.node)
		}
		// 同一 request_id 重放不再记第二次、不推进本地版本。
		ws.handleSessionMessage(ctx, nil, "", WSRequest{ID: "req-ws-1", Payload: payload})
		again := f.interventions(t)
		if len(again) != 1 || again[0].InputVersion != got.InputVersion {
			t.Fatalf("WS replay = %+v", again)
		}

		fresh := &WSHandler{AppContext: f.app}
		_, halt := fresh.applyWSDirectIntervention(ctx, nil, "", WSRequest{ID: "req-ws-1"}, f.root.ID, f.sess.Key, "WS 优先做登录页", "req-ws-1", kanban.DirectInterventionKindInstruction, got.CreatedAt)
		if !halt {
			t.Error("replay after reconnect would resubmit the worker turn")
		}

		// 匿名 WS 同样被受管会话检查拒绝，不落账本。
		anonFixture := newLCDirectAPIFixture(t, kanban.StatusRunning, true)
		anonFixture.app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "")
		anonWS := &WSHandler{AppContext: anonFixture.app}
		anonPayload := map[string]any{
			"root_id": anonFixture.root.ID, "session_key": anonFixture.sess.Key, "content": "匿名",
			"type": "chat", "agent": "claude", "intervention_kind": kanban.DirectInterventionKindInstruction,
		}
		anonWS.handleSessionMessage(ctx, nil, "", WSRequest{ID: "req-ws-anon", Payload: anonPayload})
		if len(anonFixture.interventions(t)) != 0 {
			t.Fatal("anonymous WS intervention was recorded")
		}

		// WS 主会话明确停止走窄的会话回合取消端口，不投递 Worker。
		mainFixture := newLCDirectAPIFixture(t, kanban.StatusRunning, false)
		var turns int
		mainFixture.svc.SetSessionTurnCanceller(func(context.Context, string, string) error {
			turns++
			return nil
		})
		before, _ := mainFixture.manager.Get(ctx, mainFixture.sess.Key, 0)
		beforeCount := userExchanges(before)
		mainWS := &WSHandler{AppContext: mainFixture.app}
		stopPayload := map[string]any{
			"root_id": mainFixture.root.ID, "session_key": mainFixture.sess.Key, "content": "停下来",
			"type": "chat", "agent": "claude", "intervention_kind": kanban.DirectInterventionKindStop,
		}
		mainWS.handleSessionMessage(ctx, nil, "", WSRequest{ID: "req-ws-stop", Payload: stopPayload})
		if turns != 1 {
			t.Fatalf("session turn canceller calls = %d, want 1", turns)
		}
		mainWS.handleSessionMessage(ctx, nil, "", WSRequest{ID: "req-ws-stop", Payload: stopPayload})
		if turns != 1 {
			t.Fatalf("WS stop replay calls = %d, want 1", turns)
		}
		stopList := mainFixture.interventions(t)
		if len(stopList) != 1 || stopList[0].Kind != kanban.DirectInterventionKindStop ||
			stopList[0].ControlState != kanban.DirectInterventionControlApplied {
			t.Fatalf("WS stop records = %+v", stopList)
		}
		after, _ := mainFixture.manager.Get(ctx, mainFixture.sess.Key, 0)
		if userExchanges(after) != beforeCount {
			t.Fatalf("WS stop persisted a worker turn: %d -> %d", beforeCount, userExchanges(after))
		}
	})
}

func userExchanges(s *session.Session) int {
	if s == nil {
		return 0
	}
	count := 0
	for _, ex := range s.Exchanges {
		if ex.Role == "user" {
			count++
		}
	}
	return count
}

func lcAPIAssertNoBody(t *testing.T, store *kanban.TaskStore, rootID, body string) {
	t.Helper()
	refs, err := store.ProjectInterventions().ListRouterNotificationRefs(context.Background(), rootID)
	if err != nil {
		t.Fatalf("ListRouterNotificationRefs: %v", err)
	}
	for _, ref := range refs {
		if strings.Contains(ref.NotificationJSON, body) {
			t.Fatalf("notification contains plaintext body: %s", ref.NotificationJSON)
		}
	}
}
