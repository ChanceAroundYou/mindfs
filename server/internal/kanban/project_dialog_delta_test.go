package kanban

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router P2 增量背景（G-WTQ）。
//
// 项目主对话的第二个回合只带游标之后的增量和仍待答的跨时间线原文，不重复已经进入
// 过成功回合的旧事件。游标不可信（首轮、失败、重开、提示版本不匹配、找不到消息）
// 时保守回落完整背景。

// lcDeltaAgent 在置位后让回合执行失败，用于核对失败回合后的保守回落。
type lcDeltaAgent struct {
	inner *lcContextAgent
	mu    sync.Mutex
	fail  bool
}

func (a *lcDeltaAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.mu.Lock()
	fail := a.fail
	a.mu.Unlock()
	if fail {
		return RouterAgentResult{}, errors.New("dialog turn failed")
	}
	return a.inner.RunRouterTurn(ctx, req)
}

func (a *lcDeltaAgent) CloseRouterSession(ctx context.Context, rootID, sessionKey string) error {
	return a.inner.CloseRouterSession(ctx, rootID, sessionKey)
}

type lcDeltaFixture struct {
	svc   *Service
	rs    *RouterService
	root  string
	ref   projectref.ProjectRef
	agent *lcDeltaAgent
}

func newLCDeltaFixture(t *testing.T, projectID string) *lcDeltaFixture {
	t.Helper()
	agent := &lcDeltaAgent{inner: newLCContextAgent(false)}
	svc, rs, root := newLCService(t, agent)
	return &lcDeltaFixture{svc: svc, rs: rs, root: root,
		ref: lcRef(root, projectID, "ri-delta"), agent: agent}
}

func (f *lcDeltaFixture) post(t *testing.T, in ProjectDialogMessageInput) ProjectDialogMessage {
	t.Helper()
	return f.postRef(t, f.ref, in)
}

func (f *lcDeltaFixture) postRef(t *testing.T, ref projectref.ProjectRef, in ProjectDialogMessageInput) ProjectDialogMessage {
	t.Helper()
	in.RootID, in.Ref = f.root, ref
	msg, _, err := f.svc.PostProjectDialogMessage(context.Background(), in)
	if err != nil {
		t.Fatalf("post %q: %v", in.ClientMessageID, err)
	}
	return msg
}

func (f *lcDeltaFixture) run(t *testing.T, msg ProjectDialogMessage) {
	t.Helper()
	if _, err := f.svc.RunProjectDialogTurn(context.Background(), msg, 0); err != nil {
		t.Fatalf("run %s: %v", msg.ID, err)
	}
}

func (f *lcDeltaFixture) prompt(t *testing.T, msg ProjectDialogMessage) RouterPromptEnvelope {
	t.Helper()
	env, _, err := f.svc.ProjectDialogTurnPrompt(context.Background(), msg)
	if err != nil {
		t.Fatalf("ProjectDialogTurnPrompt(%s): %v", msg.ID, err)
	}
	// These tests exercise the delta projection independently of the bounded
	// continuity handoff, which has its own receipt and watermark tests.
	filtered := env.Backgrounds[:0]
	for _, b := range env.Backgrounds {
		if !strings.HasPrefix(b.Ref, "continuity:") {
			filtered = append(filtered, b)
		}
	}
	env.Backgrounds = filtered
	return env
}

func (f *lcDeltaFixture) session(t *testing.T) *RouterSessionRecord {
	t.Helper()
	rec, err := f.svc.RouterSessionForProjectContext(context.Background(), f.root, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil {
		t.Fatalf("RouterSessionForProjectContext: %v", err)
	}
	return rec
}

func lcDeltaBackground(backgrounds []RouterPromptBackground, ref string) (RouterPromptBackground, bool) {
	for _, b := range backgrounds {
		if b.Ref == ref {
			return b, true
		}
	}
	return RouterPromptBackground{}, false
}

// lcDeltaEvent 是一条带来源的事件原文。
func lcDeltaEvent(body, clientID, replyID, source, timeline string) ProjectDialogMessageInput {
	return ProjectDialogMessageInput{
		Body: body, ClientMessageID: clientID, ReplyID: replyID,
		Origin: ProjectDialogOriginEvent, Source: source, Timeline: timeline,
	}
}

func lcDeltaUser(body, clientID, replyID, timeline string) ProjectDialogMessageInput {
	return ProjectDialogMessageInput{
		Body: body, ClientMessageID: clientID, ReplyID: replyID,
		Origin: ProjectDialogOriginUser, Source: "desktop", Timeline: timeline,
	}
}

func TestLCProjectDialogDelta(t *testing.T) {
	t.Run("replay_earlier_turn_ignores_later_cursor", func(t *testing.T) {
		f := newLCDeltaFixture(t, "proj_delta_replay")
		prior := f.post(t, lcDeltaEvent("先前约束", "e1", "r1", "worker", "task-a"))
		early := f.post(t, lcDeltaUser("先核实", "u2", "r2", "main"))
		f.run(t, early)
		f.post(t, lcDeltaUser("未来的要求", "u3", "r3", "task-b"))
		later := f.post(t, lcDeltaUser("继续", "u4", "r4", "main"))
		f.run(t, later)
		for _, msg := range []ProjectDialogMessage{early, later} {
			env := f.prompt(t, msg)
			if _, ok := lcDeltaBackground(env.Backgrounds, prior.ID); !ok {
				t.Errorf("cursor at or beyond %s lost preceding event", msg.ID)
			}
			for _, bg := range env.Backgrounds {
				if bg.Order >= msg.Sequence {
					t.Fatalf("later input was included: %+v", bg)
				}
			}
		}
	})

	t.Run("delta_after_first_successful_turn", func(t *testing.T) {
		ctx := context.Background()
		f := newLCDeltaFixture(t, "proj_delta")
		oldEvent := f.post(t, lcDeltaEvent("旧事件：CI 构建完成", "e-old", "r-old", "ci-node", "task-build"))
		first := f.post(t, lcDeltaUser("第一轮需求", "u-1", "r-1", "main"))
		// 事件随首个用户回合一起进入背景；该回合成功后游标落在 first 上。
		env1 := f.prompt(t, first)
		if _, ok := lcDeltaBackground(env1.Backgrounds, oldEvent.ID); !ok {
			t.Fatalf("first turn lost its event background: %+v", env1.Backgrounds)
		}
		f.run(t, first)
		if rec := f.session(t); rec == nil || rec.TurnID != "dialog:"+first.ID {
			t.Fatalf("session after first turn = %+v, want turn dialog:%s", rec, first.ID)
		}
		newEvent := f.post(t, lcDeltaEvent("新事件：分支已合并", "e-new", "r-new", "worker-node", "task-merge"))
		secondEvent := f.post(t, lcDeltaEvent("新事件：审批已通过", "e-new2", "r-new2", "approve-node", "task-review"))
		repair := f.post(t, ProjectDialogMessageInput{
			Body: "  第二轮纠偏：保留 worktree  \n", ClientMessageID: "u-2", ReplyID: "r-2",
			Origin: ProjectDialogOriginUser, Source: "desktop", Timeline: "main",
			Attachments: []ProjectDialogAttachment{{Kind: "text", Name: "纠偏.txt", Ref: "att-delta"}},
		})
		env, rendered, err := f.svc.ProjectDialogTurnPrompt(ctx, repair)
		if err != nil {
			t.Fatalf("second ProjectDialogTurnPrompt: %v", err)
		}
		if env.RawInput != repair.Body || env.TurnID != "dialog:"+repair.ID {
			t.Fatalf("current input changed: raw=%q turn=%q", env.RawInput, env.TurnID)
		}
		if len(env.Attachments) != 1 || env.Attachments[0].Ref != "att-delta" {
			t.Fatalf("attachments changed: %+v", env.Attachments)
		}
		if env.BusinessOpening != "" {
			t.Fatalf("business opening repeated on continuation: %q", env.BusinessOpening)
		}
		// 旧事件已经进入过成功回合，不再全量重复。
		if b, ok := lcDeltaBackground(env.Backgrounds, oldEvent.ID); ok {
			t.Fatalf("old event repeated in delta: %+v", b)
		}
		if b, ok := lcDeltaBackground(env.Backgrounds, first.ID); ok {
			t.Fatalf("same-timeline user message copied as background: %+v", b)
		}
		got, ok := lcDeltaBackground(env.Backgrounds, newEvent.ID)
		if !ok || got.Source != "worker-node" || got.Origin != ProjectDialogOriginEvent ||
			got.Timeline != "task-merge" || got.Order != newEvent.Sequence || got.Body != newEvent.Body {
			t.Fatalf("new event background = %+v ok=%v, want %+v", got, ok, newEvent)
		}
		got2, ok := lcDeltaBackground(env.Backgrounds, secondEvent.ID)
		if !ok || got2.Source != "approve-node" || got2.Order != secondEvent.Sequence {
			t.Fatalf("second new event background = %+v ok=%v", got2, ok)
		}
		var order []int64
		for _, b := range env.Backgrounds {
			if strings.HasPrefix(b.Ref, "continuity:") {
				continue
			}
			order = append(order, b.Order)
		}
		if len(order) != 2 || order[0] != newEvent.Sequence || order[1] != secondEvent.Sequence {
			t.Fatalf("background order = %v, want [%d %d]", order, newEvent.Sequence, secondEvent.Sequence)
		}
		parsed, err := ParseRouterPromptEnvelope(rendered)
		if err != nil {
			t.Fatalf("ParseRouterPromptEnvelope: %v\n%s", err, rendered)
		}
		if parsed.RawInput != repair.Body || len(parsed.Backgrounds) != len(env.Backgrounds) {
			t.Fatalf("parsed envelope = %+v", parsed)
		}
		if _, ok := lcDeltaBackground(parsed.Backgrounds, oldEvent.ID); ok {
			t.Fatal("old event repeated in rendered envelope")
		}
	})

	t.Run("pending_cross_timeline_input_survives_cursor", func(t *testing.T) {
		f := newLCDeltaFixture(t, "proj_delta_pending")
		// 游标之前的跨时间线用户原文仍未答复，必须继续作为背景保留。
		pending := f.post(t, ProjectDialogMessageInput{
			Body: "任务线程里的未答纠偏", ClientMessageID: "u-pending", ReplyID: "r-pending",
			Origin: ProjectDialogOriginUser, Source: "desktop", Timeline: "task-merge",
		})
		first := f.post(t, lcDeltaUser("第一轮需求", "u-1", "r-1", "main"))
		f.run(t, first)
		// 同时间线的用户原文落在增量区间内，也不复制成背景。
		same := f.post(t, lcDeltaUser("同线历史用户消息", "u-same", "r-same", "main"))
		newEvent := f.post(t, lcDeltaEvent("新事件：分支已合并", "e-new", "r-new", "worker-node", "task-merge"))
		repair := f.post(t, lcDeltaUser("第二轮纠偏", "u-2", "r-2", "main"))
		env := f.prompt(t, repair)
		b, ok := lcDeltaBackground(env.Backgrounds, pending.ID)
		if !ok || b.Source != "desktop" || b.Timeline != "task-merge" || b.Body != pending.Body {
			t.Fatalf("pending cross-timeline input lost: %+v ok=%v", b, ok)
		}
		if _, ok := lcDeltaBackground(env.Backgrounds, newEvent.ID); !ok {
			t.Fatalf("delta event lost: %+v", env.Backgrounds)
		}
		for _, ref := range []string{first.ID, same.ID} {
			if _, ok := lcDeltaBackground(env.Backgrounds, ref); ok {
				t.Fatal("same-timeline user message copied as background")
			}
		}
		if len(env.Backgrounds) != 2 {
			t.Fatalf("backgrounds = %+v, want pending input and delta event only", env.Backgrounds)
		}
	})

	t.Run("long_history_and_other_project_isolation", func(t *testing.T) {
		f := newLCDeltaFixture(t, "proj_delta_long")
		for i := 0; i < 120; i++ {
			n := strconv.Itoa(i)
			f.post(t, lcDeltaEvent("历史事件 "+n, "e-hist-"+n, "r-hist-"+n, "history-node", "task-history"))
		}
		first := f.post(t, lcDeltaUser("第一轮需求", "u-1", "r-1", "main"))
		f.run(t, first)
		newEvent := f.post(t, lcDeltaEvent("新事件：分支已合并", "e-new", "r-new", "worker-node", "task-merge"))
		repair := f.post(t, lcDeltaUser("第二轮纠偏", "u-2", "r-2", "main"))
		env := f.prompt(t, repair)
		if len(env.Backgrounds) != 1 || env.Backgrounds[0].Ref != newEvent.ID {
			t.Fatalf("backgrounds = %+v, want only the delta event", env.Backgrounds)
		}
		// 异项目与同项目异上下文的消息不得串进本项目背景。
		otherRef := lcRef(f.root, f.ref.ProjectID+"_other", "ri-delta")
		other := f.postRef(t, otherRef, lcDeltaEvent("另一个项目的旧事件", "e-other", "r-other", "other-node", "task-other"))
		otherContext := f.post(t, ProjectDialogMessageInput{
			Body: "同项目其他上下文的消息", ClientMessageID: "e-ctx", ReplyID: "r-ctx",
			ContextKey: ProjectTaskContextKey("t-other"),
			Origin:     ProjectDialogOriginEvent, Source: "ctx-node", Timeline: "task-ctx",
		})
		env = f.prompt(t, repair)
		if len(env.Backgrounds) != 1 || env.Backgrounds[0].Ref != newEvent.ID {
			t.Fatalf("backgrounds after cross-scope posts = %+v", env.Backgrounds)
		}
		for _, b := range env.Backgrounds {
			if b.Ref == other.ID || b.Ref == otherContext.ID || b.Source == "other-node" || b.Source == "ctx-node" {
				t.Fatalf("cross-scope message leaked: %+v", b)
			}
		}
	})

	t.Run("conservative_full_background_without_trusted_cursor", func(t *testing.T) {
		t.Run("failed_first_turn", func(t *testing.T) {
			f := newLCDeltaFixture(t, "proj_delta_failed")
			f.agent.mu.Lock()
			f.agent.fail = true
			f.agent.mu.Unlock()
			lcFullBackgroundCase(t, f)
		})
		t.Run("never_run", func(t *testing.T) {
			lcFullBackgroundCase(t, newLCDeltaFixture(t, "proj_delta_first"))
		})
		t.Run("closed_session", func(t *testing.T) {
			f := newLCDeltaFixture(t, "proj_delta_closed")
			first := f.post(t, lcDeltaUser("第一轮需求", "u-1", "r-1", "main"))
			f.run(t, first)
			f.rs.closeProjectContextSession(context.Background(), f.ref.ProjectID, ProjectMainContextKey, "test reopen")
			lcFullBackgroundCase(t, f)
		})
		t.Run("prompt_version_mismatch", func(t *testing.T) {
			f := newLCDeltaFixture(t, "proj_delta_stale")
			first := f.post(t, lcDeltaUser("第一轮需求", "u-1", "r-1", "main"))
			f.run(t, first)
			store, err := f.svc.taskStore(f.root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(context.Background(), `
UPDATE project_context_sessions SET prompt_hash = ? WHERE project_id = ? AND context_key = ?`,
				"stale-hash", f.ref.ProjectID, ProjectMainContextKey); err != nil {
				t.Fatal(err)
			}
			lcFullBackgroundCase(t, f)
		})
	})

	t.Run("preview_does_not_advance_cursor", func(t *testing.T) {
		f := newLCDeltaFixture(t, "proj_delta_preview")
		first := f.post(t, lcDeltaUser("第一轮需求", "u-1", "r-1", "main"))
		f.run(t, first)
		newEvent := f.post(t, lcDeltaEvent("新事件：分支已合并", "e-new", "r-new", "worker-node", "task-merge"))
		repair := f.post(t, lcDeltaUser("第二轮纠偏", "u-2", "r-2", "main"))
		for i := 0; i < 2; i++ {
			if env := f.prompt(t, repair); len(env.Backgrounds) != 1 || env.Backgrounds[0].Ref != newEvent.ID {
				t.Fatalf("preview %d backgrounds = %+v", i, env.Backgrounds)
			}
		}
		if rec := f.session(t); rec == nil || rec.TurnID != "dialog:"+first.ID {
			t.Fatalf("preview advanced the cursor: %+v", rec)
		}
		f.run(t, repair)
		if rec := f.session(t); rec == nil || rec.TurnID != "dialog:"+repair.ID {
			t.Fatalf("turn did not advance the cursor: %+v", rec)
		}
		follow := f.post(t, lcDeltaUser("第三轮追问", "u-3", "r-3", "main"))
		if env := f.prompt(t, follow); len(env.Backgrounds) != 0 {
			t.Fatalf("backgrounds after cursor moved = %+v, want empty", env.Backgrounds)
		}
	})
}

// lcFullBackgroundCase 在没有可信游标时要求完整背景仍然保留旧事件。
func lcFullBackgroundCase(t *testing.T, f *lcDeltaFixture) {
	t.Helper()
	oldEvent := f.post(t, lcDeltaEvent("旧事件：CI 构建完成", "e-old", "r-old", "ci-node", "task-build"))
	first := f.post(t, lcDeltaUser("第一轮需求", "u-1", "r-1", "main"))
	newEvent := f.post(t, lcDeltaEvent("新事件：分支已合并", "e-new", "r-new", "worker-node", "task-merge"))
	repair := f.post(t, lcDeltaUser("第二轮纠偏", "u-2", "r-2", "main"))
	env := f.prompt(t, repair)
	if _, ok := lcDeltaBackground(env.Backgrounds, oldEvent.ID); !ok {
		t.Fatalf("conservative fallback dropped old event: %+v", env.Backgrounds)
	}
	if _, ok := lcDeltaBackground(env.Backgrounds, newEvent.ID); !ok {
		t.Fatalf("conservative fallback dropped new event: %+v", env.Backgrounds)
	}
	if _, ok := lcDeltaBackground(env.Backgrounds, first.ID); ok {
		t.Fatal("same-timeline user message copied as background")
	}
}
