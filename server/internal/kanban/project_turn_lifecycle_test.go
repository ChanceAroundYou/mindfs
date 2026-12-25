package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type projectRequestProbe struct {
	*lcContextAgent
	inspect func(context.Context, RouterAgentRequest)
}

func (a *projectRequestProbe) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.inspect(ctx, req)
	return a.lcContextAgent.RunRouterTurn(ctx, req)
}

func TestLCProjectTurnLifetime(t *testing.T) {
	ctx := context.Background()
	agent := &projectRequestProbe{lcContextAgent: newLCContextAgent(false)}
	svc, rs, root := newLCService(t, agent)
	ref := lcRef(root, "project-life", "instance")
	msg, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: root, Ref: ref, Body: "继续核实"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	agent.inspect = func(c context.Context, r RouterAgentRequest) {
		calls++
		if _, ok := c.Deadline(); ok || r.Timeout != 0 {
			t.Errorf("implicit deadline or cancelling watchdog: %v, %v", ok, r.Timeout)
		}
		if !strings.Contains(r.DeveloperInstructions, "Project Router") || strings.Contains(r.DeveloperInstructions, "当前 Task 的负责人") || r.PromptHash == RouterPromptHash() {
			t.Error("project turn inherited task identity or prompt hash")
		}
		if !strings.Contains(r.DeveloperInstructions, "haiku") || !strings.Contains(r.DeveloperInstructions, "审批") {
			t.Error("missing worker selection or approval policy")
		}
		if got := svc.RouterStatusForRoot(root).ActiveLanes; got != 1 {
			t.Errorf("active lanes = %d during project work", got)
		}
	}
	if _, err := svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	in := ProjectContextRunInput{Ref: ref, ContextKey: ProjectTaskContextKey("x"), TaskID: "x", Prompt: "within project"}
	if _, err := rs.RunProjectContextTurn(ctx, in); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || rs.activeLanes() != 0 {
		t.Fatalf("calls=%d active=%d", calls, rs.activeLanes())
	}
	parent, stop := context.WithTimeout(ctx, time.Hour)
	defer stop()
	agent.inspect = func(c context.Context, r RouterAgentRequest) {
		want, _ := parent.Deadline()
		if got, ok := c.Deadline(); !ok || !got.Equal(want) {
			t.Errorf("parent deadline %v overridden with %v", want, got)
		}
	}
	if _, err := rs.RunProjectContextTurn(parent, in); err != nil {
		t.Fatal(err)
	}
}

func TestLCProjectTurnCancelWhileQueued(t *testing.T) {
	agent := newLCContextAgent(true)
	_, rs, root := newLCService(t, agent)
	ref := lcRef(root, "project-queue", "instance")
	in := ProjectContextRunInput{Ref: ref, ContextKey: ProjectMainContextKey, Prompt: "first"}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	run := func(ctx context.Context) <-chan lcRunOutcome {
		done := make(chan lcRunOutcome, 1)
		go func() { r, err := rs.RunProjectContextTurn(ctx, in); done <- lcRunOutcome{r, err} }()
		return done
	}
	first := run(ctx)
	agent.waitStart(t, in.ContextKey)
	other, cancel := context.WithCancel(context.Background())
	queued := run(other)
	cancel()
	select {
	case out := <-queued:
		if !errors.Is(out.err, context.Canceled) {
			t.Errorf("queued cancellation = %v", out.err)
		}
	case <-time.After(time.Second):
		t.Error("cancelled request blocked behind active turn")
	}
	stop()
	if out := lcAwait(t, first); !errors.Is(out.err, context.Canceled) {
		t.Fatalf("running cancellation = %v", out.err)
	}
	if rs.activeLanes() != 0 {
		t.Error("cancelled turn still active")
	}
}

func TestLCProjectTurnCloseStopsAgent(t *testing.T) {
	agent := newLCContextAgent(true)
	_, rs, root := newLCService(t, agent)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	in := ProjectContextRunInput{Ref: lcRef(root, "project-stop", "instance"), ContextKey: ProjectMainContextKey, Prompt: "work"}
	done := make(chan lcRunOutcome, 1)
	go func() { r, err := rs.RunProjectContextTurn(ctx, in); done <- lcRunOutcome{r, err} }()
	agent.waitStart(t, in.ContextKey)
	rs.Close()
	select {
	case out := <-done:
		if !errors.Is(out.err, context.Canceled) {
			t.Errorf("shutdown: %v", out.err)
		}
	case <-time.After(time.Second):
		stop()
		<-done
		t.Fatal("shutdown left project turn running")
	}
}

func TestLCProjectDialogOpeningAfterPreview(t *testing.T) {
	ctx := context.Background()
	a := &projectRequestProbe{lcContextAgent: newLCContextAgent(false)}
	svc, _, root := newLCService(t, a)
	ref := lcRef(root, "project-preview", "instance")
	msg, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: root, Ref: ref, Body: "需求"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ProjectDialogTurnPrompt(ctx, msg); err != nil {
		t.Fatal(err)
	}
	calls := 0
	a.inspect = func(c context.Context, r RouterAgentRequest) {
		env, err := ParseRouterPromptEnvelope(r.Prompt)
		if err != nil {
			t.Fatal(err)
		}
		if (env.BusinessOpening != "") != (calls == 0) {
			t.Errorf("call %d opening = %q", calls, env.BusinessOpening)
		}
		if calls > 0 && strings.Contains(env.TechnicalRebuild, "运行时重开") {
			t.Error("normal continuation reported a restart")
		}
		calls++
	}
	if _, err := svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	next, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: root, Ref: ref, Body: "接上轮"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunProjectDialogTurn(ctx, next, 0); err != nil {
		t.Fatal(err)
	}
}

func TestLCProjectTurnQuietCheckIsObservational(t *testing.T) {
	a := &projectRequestProbe{lcContextAgent: newLCContextAgent(false)}
	svc, rs, root := newLCService(t, a)
	legacy := svc.RouterConfig()
	legacy.TurnTimeout = 300 * time.Second
	svc.SetRouterConfig(legacy)
	a.inspect = func(ctx context.Context, r RouterAgentRequest) {
		turn, ok := ProjectContextTurnFromContext(ctx)
		if !ok {
			t.Fatal("project turn missing")
		}
		if _, ok := ctx.Deadline(); ok || r.Timeout != 0 {
			t.Error("inherited 300s task timeout")
		}
		// 注入未来的观察时间，覆盖一整夜没有流式事件的情况。
		rs.checkQuietProjectTurns(time.Now().Add(12 * time.Hour))
		if !turn.quietReported || ctx.Err() != nil || turn.ValidateToolCall(ctx, "read") != nil {
			t.Error("quiet check should only flag missing observations")
		}
		turn.ObserveActivity()
		rs.checkQuietProjectTurns(time.Now())
		if turn.quietReported {
			t.Error("new activity should clear the quiet indication")
		}
	}
	_, err := rs.RunProjectContextTurn(context.Background(), ProjectContextRunInput{Ref: lcRef(root, "project-quiet", "instance"), ContextKey: ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLCProjectTurnExplicitDeadline(t *testing.T) {
	a := &projectRequestProbe{lcContextAgent: newLCContextAgent(false)}
	_, rs, root := newLCService(t, a)
	a.inspect = func(ctx context.Context, r RouterAgentRequest) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > time.Hour || r.Timeout != 0 {
			t.Errorf("explicit deadline=%v ok=%v watchdog=%v", deadline, ok, r.Timeout)
		}
	}
	_, err := rs.RunProjectContextTurn(context.Background(), ProjectContextRunInput{Ref: lcRef(root, "project-limit", "instance"), ContextKey: ProjectMainContextKey, Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLCProjectTurnDisableInvalidatesCallbacks(t *testing.T) {
	svc, rs, root := newLCService(t, newLCContextAgent(false))
	ctx := context.Background()
	c, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{Ref: lcRef(root, "project-disable", "instance"), ContextKey: ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := rs.BeginProjectContextTurn(ctx, c, "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.FinishProjectContextTurn(ctx, turn)
	svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	if err := turn.ValidateToolCall(ctx, "read"); !errors.Is(err, ErrProjectContextTurnInactive) {
		t.Errorf("disabled router still owns callback: %v", err)
	}
}
