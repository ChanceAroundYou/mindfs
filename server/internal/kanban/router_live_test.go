package kanban

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestRouterLiveTuning(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	var live atomic.Pointer[RouterTuning]
	cfg := RouterConfig{Mode: RouterModeRoute, Agent: "claude", Model: "haiku", Effort: "low",
		LiveTuning: func() (RouterTuning, bool) {
			if v := live.Load(); v != nil {
				return *v, true
			}
			return RouterTuning{}, false
		}}
	f.svc.SetRouterConfig(cfg)
	before := f.svc.RouterConfig()
	live.Store(&RouterTuning{Agent: "claude", Model: "sonnet", Effort: "high", TurnTimeout: 55 * time.Second, IdleClose: 2 * time.Minute})
	got := f.svc.RouterConfig()
	if got.Model != "sonnet" || got.TurnTimeout != 55*time.Second || got.IdleClose != 2*time.Minute ||
		got.Mode != RouterModeRoute || before.Model != "haiku" || before.LiveTuning != nil {
		t.Fatalf("expected new defaults and immutable earlier snapshot, got %s/%s; earlier=%s", got.Model, got.Effort, before.Model)
	}
	if _, _, err := f.activity.CreateUserActivityWithSelection(t.Context(), "task-1", "使用新配置", CommentWorkflowChoiceEmpty, nil, TurnSelection{}); err != nil {
		t.Fatal(err)
	}
	assertRouterTurnConfig(t, f.agent, "claude", "sonnet", "high")
}

func TestRouterLiveTuningBetweenProjectTurns(t *testing.T) {
	agent := newLCContextAgent(true)
	svc, _, root := newLCService(t, agent)
	ref := lcRef(root, "project_live", "instance")
	var current atomic.Pointer[RouterTuning]
	current.Store(&RouterTuning{Model: "haiku"})
	cfg := svc.RouterConfig()
	cfg.LiveTuning = func() (RouterTuning, bool) { return *current.Load(), true }
	svc.SetRouterConfig(cfg)
	var key string
	for i, model := range []string{"haiku", "sonnet"} {
		msg, _, err := svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{
			RootID: root, Ref: ref, Body: model, ClientMessageID: model, Source: "desktop",
		})
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		go func() {
			defer close(started)
			select {
			case <-t.Context().Done():
				return
			case k := <-agent.starts:
				if i == 0 {
					current.Store(&RouterTuning{Model: "sonnet"})
				}
				agent.releaseChannel(k) <- struct{}{}
			}
		}()
		res, err := svc.RunProjectDialogTurn(t.Context(), msg, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		<-started
		if res.Session == nil || res.Session.Model != model || res.Session.SessionKey == "" ||
			(i > 0 && res.Session.SessionKey != key) {
			t.Fatalf("turn %d did not retain its model and session: %+v", i, res.Session)
		}
		key = res.Session.SessionKey
	}
}
