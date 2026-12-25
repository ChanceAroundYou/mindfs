package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

func TestLCProjectDialogAtomicAcceptance(t *testing.T) {
	ctx := t.Context()
	svc, _, rootID := newLCService(t, newLCContextAgent(false))
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatal(err)
	}
	ref := lcRef(rootID, "proj_atomic", "ri-atomic")
	in := ProjectDialogMessageInput{RootID: rootID, Ref: ref, ClientMessageID: "request-1", Body: "  暂停派发。\n"}
	scope := projectDialogScopeKey(ref.ProjectID, ProjectMainContextKey)
	ledger := routerReplyLedgerForDB(store.db)
	if err := ledger.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
CREATE TRIGGER fail_pending BEFORE INSERT ON router_pending_user_inputs
BEGIN SELECT RAISE(ABORT, 'pending storage failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, queued, err := svc.PostProjectDialogMessage(ctx, in); queued || err == nil || !strings.Contains(err.Error(), "pending storage failure") {
		t.Fatalf("fault did not reach pending input: queued=%v err=%v", queued, err)
	}
	messages, err := svc.ProjectDialogMessages(ctx, rootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || len(messages) != 0 {
		t.Fatalf("failed acceptance left %d visible messages: %v", len(messages), err)
	}
	if _, err := store.db.ExecContext(ctx, "DROP TRIGGER fail_pending"); err != nil {
		t.Fatal(err)
	}
	msg, queued, err := svc.PostProjectDialogMessage(ctx, in)
	if err != nil || !queued || msg.Sequence != 1 {
		t.Fatalf("retry: %+v queued=%v err=%v", msg, queued, err)
	}
	replay := func() {
		t.Helper()
		dupe, queued, err := svc.PostProjectDialogMessage(ctx, in)
		if err != nil || queued || dupe.ID != msg.ID {
			t.Fatalf("replay: %+v queued=%v err=%v", dupe, queued, err)
		}
	}
	replay()
	pending, err := ledger.PendingUserInputs(ctx, rootID, scope)
	if err != nil || len(pending) != 1 || pending[0].MessageID != msg.ID || pending[0].Body != in.Body {
		t.Fatalf("pending after replay: %+v err=%v", pending, err)
	}
	if ok, err := ledger.MarkPendingUserInputAnswered(ctx, rootID, scope, msg.ID, "answer"); err != nil || !ok {
		t.Fatalf("answer: ok=%v err=%v", ok, err)
	}
	replay()
	if pending, err := ledger.PendingUserInputs(ctx, rootID, scope); err != nil || len(pending) != 0 {
		t.Fatalf("replay reopened answered input: %+v err=%v", pending, err)
	}
}

// TestLCRouter228ProjectDialog 覆盖项目主对话不造空 Task、原文/附件引用保真、
// 多来源/多时间线关联、业务开场与技术重建分离，以及复用 2a 授权回合。
func TestLCRouter228ProjectDialog(t *testing.T) {
	t.Run("raw_attachments_no_task", func(t *testing.T) {
		ctx := context.Background()
		svc, _, rootID := newLCService(t, newLCContextAgent(false))
		svc.SetProjectOwnerIndexPort(&lcOwnerIndex{owners: map[string]string{}})
		ref := lcRef(rootID, "proj_2b_raw", "ri-2b")
		raw := "  第一行保留开头空格  \n\n第二行保留结尾换行  \n"
		attachments := []ProjectDialogAttachment{
			{Order: 9, Kind: "image", Name: "截图二", Source: "desktop", Ref: "att-2", ContentType: "image/png", Size: 22},
			{Order: 2, Kind: "file", Name: "日志一", Source: "desktop", Ref: "att-1", Path: "/tmp/a.log", Size: 11},
		}
		msg, queued, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, ContextKey: ProjectMainContextKey,
			Body: raw, ClientMessageID: "c-raw", ReplyID: "reply-raw",
			Source: "desktop", Origin: ProjectDialogOriginUser, Timeline: "main",
			Attachments: attachments,
		})
		if err != nil {
			t.Fatalf("PostProjectDialogMessage: %v", err)
		}
		if !queued {
			t.Fatal("queued = false, want true")
		}
		if msg.Body != raw {
			t.Fatalf("stored body = %q, want raw %q", msg.Body, raw)
		}
		if msg.RootID != rootID || msg.ProjectID != "proj_2b_raw" || msg.ContextKey != ProjectMainContextKey {
			t.Fatalf("identity = %+v", msg)
		}
		if msg.OwnerID != ProjectMainContextKey {
			t.Fatalf("owner = %q, want %q", msg.OwnerID, ProjectMainContextKey)
		}
		if len(msg.Attachments) != 2 || msg.Attachments[0].Ref != "att-2" || msg.Attachments[0].Order != 1 ||
			msg.Attachments[1].Ref != "att-1" || msg.Attachments[1].Order != 2 {
			t.Fatalf("attachments = %+v, want input order with order 1,2", msg.Attachments)
		}
		// 项目主对话不创建空 Task。
		store, err := svc.taskStore(rootID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		var taskCount int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE root_id = ?`, rootID).Scan(&taskCount); err != nil {
			t.Fatalf("count tasks: %v", err)
		}
		// 新服务基础库可能含模板任务行；这里只要求不存在 project:<id> 空壳任务。
		var shellCount int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id = ? OR id = ?`,
			"project:proj_2b_raw", "proj_2b_raw").Scan(&shellCount); err != nil {
			t.Fatalf("count shell tasks: %v", err)
		}
		if shellCount != 0 {
			t.Fatalf("project main dialog created shell task(s): %d (all tasks=%d)", shellCount, taskCount)
		}
		// 空正文只做校验拒绝，不落库。
		if _, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: " \n\t ", ClientMessageID: "c-empty",
		}); !errors.Is(err, ErrEmptyActivityBody) {
			t.Fatalf("blank body error = %v, want ErrEmptyActivityBody", err)
		}
		// 幂等：同 client id / reply id 不新增，新 client id 同文仍是一条新消息。
		dupe, queued, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: raw, ClientMessageID: "c-raw", ReplyID: "reply-raw",
			Source: "desktop", Origin: ProjectDialogOriginUser, Timeline: "main", Attachments: attachments,
		})
		if err != nil || queued || dupe.ID != msg.ID || dupe.Sequence != msg.Sequence {
			t.Fatalf("idempotent post = %+v queued=%v err=%v", dupe, queued, err)
		}
		same, queued, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: raw, ClientMessageID: "c-raw-2", ReplyID: "reply-raw-2",
			Timeline: "main",
		})
		if err != nil || !queued || same.ID == msg.ID || same.Body != raw {
			t.Fatalf("same-text new message = %+v queued=%v err=%v", same, queued, err)
		}
		messages, err := svc.ProjectDialogMessages(ctx, rootID, "proj_2b_raw", ProjectMainContextKey)
		if err != nil || len(messages) != 2 {
			t.Fatalf("messages = %+v err=%v, want 2", messages, err)
		}
		// 用户输入登记待答问题；重复投递不会重置幂等状态。
		ledger := routerReplyLedgerForDB(store.db)
		scopeKey := projectDialogScopeKey("proj_2b_raw", ProjectMainContextKey)
		pending, err := ledger.PendingUserInputs(ctx, rootID, scopeKey)
		if err != nil || len(pending) != 2 || pending[0].Body != raw {
			t.Fatalf("pending user inputs = %+v err=%v", pending, err)
		}
	})

	t.Run("multiline_sources_background_and_prompt", func(t *testing.T) {
		ctx := context.Background()
		svc, _, rootID := newLCService(t, newLCContextAgent(false))
		ref := lcRef(rootID, "proj_2b_prompt", "ri-2b")
		post := func(in ProjectDialogMessageInput) ProjectDialogMessage {
			t.Helper()
			in.RootID, in.Ref = rootID, ref
			msg, _, err := svc.PostProjectDialogMessage(ctx, in)
			if err != nil {
				t.Fatalf("post %s: %v", in.ClientMessageID, err)
			}
			return msg
		}
		first := post(ProjectDialogMessageInput{
			Body: "第一条主对话，开头和结尾都保留 \n", ClientMessageID: "c1", ReplyID: "r1",
			Origin: ProjectDialogOriginUser, Source: "desktop", Timeline: "main",
		})
		bg := post(ProjectDialogMessageInput{
			Body: "worker 汇报：分支已合并\n", ClientMessageID: "c2", ReplyID: "r2",
			Origin: ProjectDialogOriginSourceBackground, Source: "worker-node", Timeline: "task-merge",
		})
		otherTimelineUser := post(ProjectDialogMessageInput{
			Body: "任务线程里的历史用户消息", ClientMessageID: "c3", ReplyID: "r3",
			Origin: ProjectDialogOriginUser, Source: "desktop", Timeline: "task-merge",
		})
		current := post(ProjectDialogMessageInput{
			Body: "  当前纠偏：保留 worktree，先不要删除  \n", ClientMessageID: "c4", ReplyID: "r4",
			Origin: ProjectDialogOriginUser, Source: "desktop", Timeline: "main",
			Attachments: []ProjectDialogAttachment{{Kind: "text", Name: "纠偏.txt", Ref: "att-c"}},
		})
		// 来源背景不登记成用户待答问题。
		store, err := svc.taskStore(rootID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		ledger := routerReplyLedgerForDB(store.db)
		scopeKey := projectDialogScopeKey("proj_2b_prompt", ProjectMainContextKey)
		pending, err := ledger.PendingUserInputs(ctx, rootID, scopeKey)
		if err != nil {
			t.Fatalf("pending: %v", err)
		}
		if len(pending) != 3 {
			t.Fatalf("pending count = %d, want 3 user inputs (background excluded)", len(pending))
		}
		for _, p := range pending {
			if p.Body == bg.Body {
				t.Fatalf("background message %s was registered as pending user input", bg.ID)
			}
		}
		env, rendered, err := svc.ProjectDialogTurnPrompt(ctx, current)
		if err != nil {
			t.Fatalf("ProjectDialogTurnPrompt: %v", err)
		}
		if env.RawInput != current.Body {
			t.Fatalf("raw input = %q, want %q", env.RawInput, current.Body)
		}
		if env.Kind != RouterPromptKindUser || env.TurnID != "dialog:"+current.ID {
			t.Fatalf("envelope identity = kind %q turn %q", env.Kind, env.TurnID)
		}
		if len(env.Attachments) != 1 || env.Attachments[0].Ref != "att-c" {
			t.Fatalf("attachments = %+v", env.Attachments)
		}
		// 背景只包含非同时间线/非用户来源；同一 main 时间线的 first 不复制成背景。
		var foundBG, foundOther bool
		for _, b := range env.Backgrounds {
			if b.Ref == first.ID {
				t.Fatalf("same-timeline prior user message leaked into backgrounds: %+v", b)
			}
			if b.Ref == bg.ID {
				foundBG = b.Source == "worker-node" && b.Origin == ProjectDialogOriginSourceBackground &&
					b.Timeline == "task-merge" && b.Body == bg.Body && b.Order == bg.Sequence
			}
			if b.Ref == otherTimelineUser.ID {
				foundOther = b.Timeline == "task-merge" && b.Body == otherTimelineUser.Body
			}
		}
		if !foundBG || !foundOther {
			t.Fatalf("backgrounds = %+v, want background and cross-timeline user with source metadata", env.Backgrounds)
		}
		if strings.TrimSpace(env.BusinessOpening) == "" || strings.TrimSpace(env.TechnicalRebuild) == "" {
			t.Fatalf("opening/tech rebuild = %q / %q, want both on first turn", env.BusinessOpening, env.TechnicalRebuild)
		}
		parsed, err := ParseRouterPromptEnvelope(rendered)
		if err != nil {
			t.Fatalf("ParseRouterPromptEnvelope: %v\n%s", err, rendered)
		}
		if parsed.RawInput != current.Body || parsed.ReplyID != "r4" || len(parsed.Backgrounds) != len(env.Backgrounds) {
			t.Fatalf("parsed = %+v", parsed)
		}
		content, dev, structured, err := SplitRouterPromptForRuntime(rendered, "原开发者指令")
		if err != nil || !structured {
			t.Fatalf("SplitRouterPromptForRuntime structured=%v err=%v", structured, err)
		}
		if !strings.HasPrefix(content, current.Body) || !strings.Contains(content, "att-c") {
			t.Fatalf("content = %q, want current raw input + attachment ref", content)
		}
		if strings.Contains(content, bg.Body) || strings.Contains(content, env.BusinessOpening) || strings.Contains(content, env.TechnicalRebuild) {
			t.Fatalf("content leaked background/opening/tech: %q", content)
		}
		if !strings.Contains(dev, "原开发者指令") || !strings.Contains(dev, bg.Body) ||
			!strings.Contains(dev, "不是当前用户指令") || !strings.Contains(dev, env.BusinessOpening) ||
			!strings.Contains(dev, env.TechnicalRebuild) || !strings.Contains(dev, "source=worker-node") {
			t.Fatalf("developer = %q, want original dev + sourced background/opening/tech", dev)
		}

		// 预览不消耗开场；完成一次真实回合并关闭其运行时后才出现重建提示。
		if _, err := svc.RunProjectDialogTurn(ctx, current, 0); err != nil {
			t.Fatal(err)
		}
		svc.RouterServiceForRoot(rootID).closeProjectContextSession(ctx, ref.ProjectID, ProjectMainContextKey, "test reopen")
		next := post(ProjectDialogMessageInput{
			Body: "第二个问题：删除何时需要审批？", ClientMessageID: "c5", ReplyID: "r5",
			Origin: ProjectDialogOriginUser, Source: "desktop", Timeline: "main",
		})
		env2, _, err := svc.ProjectDialogTurnPrompt(ctx, next)
		if err != nil {
			t.Fatalf("second ProjectDialogTurnPrompt: %v", err)
		}
		if env2.BusinessOpening != "" {
			t.Fatalf("business opening repeated on second turn: %q", env2.BusinessOpening)
		}
		if !strings.Contains(env2.TechnicalRebuild, "重开") || !strings.Contains(env2.TechnicalRebuild, "只重建技术上下文") {
			t.Fatalf("second technical rebuild = %q, want reopened-only notice", env2.TechnicalRebuild)
		}
	})

	t.Run("run_through_2a_context", func(t *testing.T) {
		ctx := context.Background()
		svc, _, rootID := newLCService(t, newLCContextAgent(false))
		ref := lcRef(rootID, "proj_2b_run", "ri-2b")
		msg, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: "通过项目上下文授权回合执行",
			ClientMessageID: "c-run", ReplyID: "r-run", Source: "desktop",
		})
		if err != nil {
			t.Fatalf("PostProjectDialogMessage: %v", err)
		}
		res, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
		if err != nil {
			t.Fatalf("RunProjectDialogTurn: %v", err)
		}
		if res.Result.FinalText != "reply:"+ProjectMainContextKey {
			t.Fatalf("final text = %q, want 2a context agent reply", res.Result.FinalText)
		}
		if res.Context.ProjectID != "proj_2b_run" || res.Context.ContextKey != ProjectMainContextKey {
			t.Fatalf("context = %+v", res.Context)
		}
		store, err := svc.taskStore(rootID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id LIKE 'project:%'`).Scan(&count); err != nil {
			t.Fatalf("count shell tasks: %v", err)
		}
		if count != 0 {
			t.Fatalf("RunProjectDialogTurn created %d project shell task(s)", count)
		}
	})

	t.Run("invalid_ref_and_context_key_rejected", func(t *testing.T) {
		ctx := context.Background()
		svc, _, rootID := newLCService(t, newLCContextAgent(false))
		bad := projectref.ProjectRef{ProjectID: "proj_bad", NodeID: "", RootID: rootID, RootInstance: "ri", Revision: 0}
		if _, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: bad, Body: "x",
		}); !errors.Is(err, ErrProjectInvalidRef) {
			t.Fatalf("invalid ref error = %v, want ErrProjectInvalidRef", err)
		}
		good := lcRef(rootID, "proj_bad", "ri")
		if _, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: good, ContextKey: "../escape", Body: "x",
		}); !errors.Is(err, ErrProjectContextInvalidKey) {
			t.Fatalf("bad context key error = %v, want ErrProjectContextInvalidKey", err)
		}
		// 附件 JSON 往返保持顺序。
		raw, _ := json.Marshal([]ProjectDialogAttachment{{Kind: "file", Ref: "a"}, {Kind: "image", Ref: "b"}})
		var atts []ProjectDialogAttachment
		if err := json.Unmarshal(raw, &atts); err != nil || len(atts) != 2 || atts[1].Ref != "b" {
			t.Fatalf("attachments roundtrip = %+v err=%v", atts, err)
		}
	})
}
