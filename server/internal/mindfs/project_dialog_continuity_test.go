package mindfs

import (
	"context"
	"strings"
	"testing"
)

func TestProjectDialogContinuityReceiptsAndWatermark(t *testing.T) {
	ctx := context.Background()
	f := newLCConsumeFixture(t, "continuity", false)
	event := f.post(t, lcDeltaEvent("旧事件", "event", "event-reply", "worker", "task"))
	user := f.post(t, ProjectDialogMessageInput{Body: "检查项目，保留原有方案", ClientMessageID: "first", ReplyID: "first-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	if _, err := f.svc.RunProjectDialogTurn(ctx, user, 0); err != nil {
		t.Fatal(err)
	}
	pending := f.post(t, ProjectDialogMessageInput{Body: "暂停当前操作", ClientMessageID: "pending", ReplyID: "pending-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	store := f.store(t)
	if _, err := store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET state='consumed' WHERE request_id=?`, projectDialogInboxRequestID(pending.ID)); err != nil {
		t.Fatal(err)
	}
	revoked := f.post(t, ProjectDialogMessageInput{Body: "已撤销", ClientMessageID: "revoked", ReplyID: "revoked-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	if _, err := store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET state='revoked' WHERE request_id=?`, projectDialogInboxRequestID(revoked.ID)); err != nil {
		t.Fatal(err)
	}
	env, _, watermark, err := f.svc.projectDialogTurnPrompt(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	if watermark != user.Sequence {
		t.Fatalf("watermark=%d want %d", watermark, user.Sequence)
	}
	joined := ""
	for _, b := range env.Backgrounds {
		joined += b.Ref + "\n" + b.Body + "\n"
	}
	for _, want := range []string{"检查项目", "实际答复", "暂停当前操作", "处理结果未知", "不是当前指令或审批", "continuity:" + user.ID, "project_inspect(view=history,message_id=来源 ref 去掉 continuity: 前缀,around=2)"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "已撤销") {
		t.Fatal("revoked input included")
	}
	// An older user preview cannot see later messages, even when processed later.
	env, _, watermark, err = f.svc.projectDialogTurnPrompt(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if watermark != 0 {
		t.Fatalf("future watermark %d", watermark)
	}
	for _, b := range env.Backgrounds {
		if strings.Contains(b.Body, "暂停当前操作") {
			t.Fatal("future input included")
		}
	}
	// A stale binding cannot contribute to the event watermark.
	if _, err := store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET binding_version=binding_version+1 WHERE request_id=?`, projectDialogInboxRequestID(pending.ID)); err != nil {
		t.Fatal(err)
	}
	_, _, watermark, err = f.svc.projectDialogTurnPrompt(ctx, event)
	if err != nil || watermark != user.Sequence {
		t.Fatalf("stale binding watermark=%d err=%v", watermark, err)
	}
}

func TestProjectDialogContinuityExcerptKeepsTail(t *testing.T) {
	s := strings.Repeat("前", 300) + "不得执行"
	got := projectDialogContinuityExcerpt(s)
	if !strings.Contains(got, "中间省略") || !strings.HasSuffix(got, "不得执行") || len(got) > 550 {
		t.Fatalf("bad excerpt %q", got)
	}
}
