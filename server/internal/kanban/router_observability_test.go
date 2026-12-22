package kanban

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

// 线上排查靠 journalctl：只有错误路径才打日志，而模型失败不能只靠用户截图。
// S4 起失败不再自动回落 Worker，日志必须留下 task、耗时和失败原因，便于定位
// 后确认用户重发留言是否能恢复。
func TestFinishModelFailureLogsOutcome(t *testing.T) {
	store := newRouterEventStore(t)
	rs := &RouterService{store: store}
	decision := &RouterDecision{
		ID:               "dec-failed-log",
		RootID:           "root-a",
		TaskID:           "task-1",
		UserActivityID:   "act-user",
		TriggerKind:      RouterTriggerUserMessage,
		TurnID:           "turn-1",
		RouterSessionKey: "router-task-1",
	}

	out := captureRouterLog(t, "[router] failed", func() {
		rs.finishModelFailure(context.Background(), RouterConfig{}, decision,
			time.Now().Add(-90*time.Second),
			errors.New("persist turn blocks: context deadline exceeded"), false)
	})

	for _, want := range []string{"[router] failed", "task=task-1", "latency_ms=", "context deadline exceeded"} {
		if !strings.Contains(out, want) {
			t.Fatalf("failed log %q missing %q", out, want)
		}
	}
	if strings.Contains(out, "fallback") {
		t.Fatalf("failed log %q must not mention fallback", out)
	}
}

// route 模式的应用结果同理：只看到「模型回了话」不够，还要知道这一轮到底
// 落成了 applied 还是 fallback、用了几个动作、花了多久。
func TestRouterRouteAppliedLogsOutcome(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	ctx := context.Background()

	out := captureRouterLog(t, "[router] applied", func() {
		if _, _, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil); err != nil {
			t.Errorf("CreateUserActivity: %v", err)
		}
		f.waitDecision(t, RouterDecisionApplied)
	})
	for _, want := range []string{"[router] applied", "task=task-1", "actions=1", "kinds=say"} {
		if !strings.Contains(out, want) {
			t.Fatalf("applied log %q missing %q", out, want)
		}
	}
}

type routerLogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *routerLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}
func (c *routerLogCapture) snapshot() string { c.mu.Lock(); defer c.mu.Unlock(); return c.buf.String() }

func captureRouterLog(t *testing.T, marker string, fn func()) string {
	t.Helper()
	var buf routerLogCapture
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	}()
	fn()
	// The decision row can become visible before the asynchronous log write.
	waitForCondition(t, func() bool { return strings.Contains(buf.snapshot(), marker) })
	return buf.snapshot()
}
