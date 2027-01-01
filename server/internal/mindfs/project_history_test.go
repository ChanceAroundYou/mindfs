package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProjectHistoryReadScopedStablePages(t *testing.T) {
	f := newLCConsumeFixture(t, "history-project", false)
	ctx := context.Background()
	first := f.post(t, ProjectDialogMessageInput{Body: "用户方案 alpha", ClientMessageID: "h1", ReplyID: "hr1", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	if _, err := f.svc.RunProjectDialogTurn(ctx, first, 0); err != nil {
		t.Fatal(err)
	}
	// Internal event is deliberately adjacent in sequence but must not appear.
	f.post(t, lcDeltaEvent("internal secret", "internal", "internal-reply", "worker", "task"))
	second := f.post(t, ProjectDialogMessageInput{Body: "用户确认 beta", ClientMessageID: "h2", ReplyID: "hr2", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	all := []ProjectDialogMessage{first, second}
	for i := 0; i < 10; i++ {
		all = append(all, f.post(t, ProjectDialogMessageInput{Body: "用户历史正文", ClientMessageID: "page-" + string(rune('a'+i)), ReplyID: "page-reply-" + string(rune('a'+i)), Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"}))
	}
	store := f.store(t)
	if _, err := store.db.ExecContext(ctx, `UPDATE router_reply_ledger SET body='uniqueanswerphrase' WHERE root_id=? AND reply_id=?`, f.root, "answer:"+first.ID); err != nil {
		t.Fatal(err)
	}
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, Ref: b.Ref, holder: f.rs}
	tool := (&routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) { return &routerReadTarget{}, nil }}).projectInspect(turn)
	if _, err := tool.Handler(ctx, []byte(`{"view":"history","message_id":"`+first.ID+`"}`)); err != nil {
		t.Fatalf("history selector was rejected: %v", err)
	}
	if _, err := tool.Handler(ctx, []byte(`{"view":"resources","after_time":"2026-12-01T00:00:00Z"}`)); err != ErrProjectDialogResultInvalid {
		t.Fatalf("non-history view accepted time selector: %v", err)
	}
	read := func(a projectHistoryArgs) map[string]any {
		t.Helper()
		raw, err := projectHistoryRead(ctx, turn, store, a)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	snapshot := all[len(all)-1].Sequence
	page := read(projectHistoryArgs{Query: "用户", SnapshotSeq: snapshot})
	items := page["items"].([]any)
	if len(items) != 10 || page["truncated"] != true || strings.Contains(string(mustJSON(t, page)), "internal secret") {
		t.Fatalf("wrong history page: %s", mustJSON(t, page))
	}
	inserted := f.post(t, ProjectDialogMessageInput{Body: "用户追加", ClientMessageID: "after-page", ReplyID: "after-page-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	latest := read(projectHistoryArgs{Query: "追加"})
	if len(latest["items"].([]any)) != 1 || int64(latest["snapshot_seq"].(float64)) != inserted.Sequence {
		t.Fatalf("missing update %v", latest)
	}
	older := read(projectHistoryArgs{BeforeSeq: int64(page["before_seq"].(float64)), SnapshotSeq: snapshot})
	olderItems := older["items"].([]any)
	if len(olderItems) != 2 || older["truncated"] != false || older["before_seq"] != nil {
		t.Fatalf("unstable continuation: %s", mustJSON(t, older))
	}
	seen := map[string]bool{}
	for _, group := range [][]any{items, olderItems} {
		for _, raw := range group {
			id := raw.(map[string]any)["message_id"].(string)
			if seen[id] {
				t.Fatalf("duplicate across pages: %s", id)
			}
			seen[id] = true
		}
	}
	if len(seen) != len(all) {
		t.Fatalf("cross-page coverage=%d want=%d", len(seen), len(all))
	}
	minTime := "0001-01-01T00:00:00Z"
	if got := read(projectHistoryArgs{AfterTime: minTime})["items"].([]any); len(got) != 10 {
		t.Fatalf("year-one after_time treated as unbounded: %d items", len(got))
	}
	if got := read(projectHistoryArgs{BeforeTime: minTime})["items"].([]any); len(got) != 0 {
		t.Fatalf("year-one before_time treated as unbounded: %d items", len(got))
	}
	for _, msg := range all {
		if !seen[msg.ID] {
			t.Fatalf("history dropped %s", msg.ID)
		}
	}
	if got := items[0].(map[string]any)["message_id"]; got != all[2].ID {
		t.Fatalf("first page starts at %v, want %s", got, all[2].ID)
	}
	if got := olderItems[0].(map[string]any)["message_id"]; got != first.ID {
		t.Fatalf("older page starts at %v, want %s", got, first.ID)
	}
	byID := read(projectHistoryArgs{MessageID: second.ID, Around: 1, SnapshotSeq: snapshot})
	if got := len(byID["items"].([]any)); got != 3 {
		t.Fatalf("around returned %d messages: %s", got, mustJSON(t, byID))
	}
	if _, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{MessageID: "missing", SnapshotSeq: snapshot}); err == nil {
		t.Fatal("missing message accepted")
	}
	answerMatch := read(projectHistoryArgs{Query: "uniqueanswerphrase", SnapshotSeq: snapshot})["items"].([]any)
	if len(answerMatch) != 1 || answerMatch[0].(map[string]any)["message_id"] != first.ID || answerMatch[0].(map[string]any)["answer"] == nil {
		t.Fatalf("answer search did not return validated reply: %s", mustJSON(t, answerMatch))
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE router_reply_ledger SET body=? WHERE reply_id=?`, strings.Repeat("长", 48004), "answer:"+first.ID); err != nil {
		t.Fatal(err)
	}
	original := read(projectHistoryArgs{MessageID: first.ID})["items"].([]any)[0].(map[string]any)["answer"].(map[string]any)
	more := read(projectHistoryArgs{MessageID: first.ID, AnswerOffset: int(original["body_next_offset"].(float64))})["items"].([]any)[0].(map[string]any)["answer"].(map[string]any)
	if more["truncated"] != false || original["body"].(string)+more["body"].(string) != strings.Repeat("长", 48004) {
		t.Fatal("answer lost across pages")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE router_reply_ledger SET reply_to_id='wrong-message' WHERE root_id=? AND reply_id=?`, f.root, "answer:"+first.ID); err != nil {
		t.Fatal(err)
	}
	missingEvidence := read(projectHistoryArgs{Query: "uniqueanswerphrase", SnapshotSeq: snapshot})["items"].([]any)
	if len(missingEvidence) != 0 {
		t.Fatalf("reply with damaged linkage was searchable: %s", mustJSON(t, missingEvidence))
	}
	_, err := store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET binding_version=binding_version+1 WHERE request_id=?`, "dialog:"+first.ID)
	must(t, err, "move old request out of binding")
	if _, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{MessageID: first.ID, Around: 1}); err != ErrProjectDialogResultNotFound {
		t.Fatalf("foreign anchor: %v", err)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProjectHistoryTextPageContinuesExactly(t *testing.T) {
	text := strings.Repeat("字", 48003)
	first, next := projectHistoryTextPage(text, 0)
	second, end := projectHistoryTextPage(text, next)
	if len([]rune(first)) != 48000 || next != 48000 || second != "字字字" || end != 0 {
		t.Fatalf("bad continuation: first=%d next=%d second=%q end=%d", len([]rune(first)), next, second, end)
	}
}

func TestProjectHistoryByTaskAndTime(t *testing.T) {
	f := newLCConsumeFixture(t, "history-task-project", false)
	ctx := context.Background()
	first := f.post(t, ProjectDialogMessageInput{Body: "原始项目要求：保留确认条款", ClientMessageID: "history-task-source", ReplyID: "history-task-answer", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	if _, err := f.svc.RunProjectDialogTurn(ctx, first, 0); err != nil {
		t.Fatal(err)
	}
	store := f.store(t)
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	off := false
	d, _, _, err := f.svc.CreateBoundProjectTaskOnce(WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: first.ID, Goal: "保留确认条款"}), CreateTaskInput{RootID: f.root, Name: "保留确认条款", Input: first.Body, StartImmediately: &off}, b)
	if err != nil {
		t.Fatal(err)
	}
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, Ref: b.Ref, holder: f.rs}
	raw, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{Task: d.Task.ID})
	if err != nil {
		t.Fatal(err)
	}
	explicit, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{Task: d.Task.ID, Around: 2})
	if err != nil || explicit != raw {
		t.Fatalf("explicit default task context: %v %s", err, explicit)
	}
	for _, args := range []projectHistoryArgs{
		{Task: d.Task.ID, Around: 5}, {Task: d.Task.ID, Around: -1}, {Around: 1},
		{Task: d.Task.ID, Around: 2, MessageID: first.ID}, {Task: d.Task.ID, Around: 2, AnswerOffset: 5},
	} {
		if _, err := projectHistoryRead(ctx, turn, store, args); err != ErrProjectDialogResultInvalid {
			t.Fatalf("invalid history context %+v: %v", args, err)
		}
	}
	var byTask map[string]any
	if err := json.Unmarshal([]byte(raw), &byTask); err != nil {
		t.Fatal(err)
	}
	items := byTask["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["message_id"] != first.ID || items[0].(map[string]any)["body"] != first.Body {
		t.Fatalf("task source not recovered: %s", mustJSON(t, byTask))
	}

	second := f.post(t, ProjectDialogMessageInput{Body: "后续确认", ClientMessageID: "history-time-next", ReplyID: "history-time-next-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	raw, err = projectHistoryRead(ctx, turn, store, projectHistoryArgs{AfterTime: first.CreatedAt.Format(time.RFC3339Nano), BeforeTime: second.CreatedAt.Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	var byTime map[string]any
	if err := json.Unmarshal([]byte(raw), &byTime); err != nil {
		t.Fatal(err)
	}
	timed := byTime["items"].([]any)
	if len(timed) != 1 || timed[0].(map[string]any)["message_id"] != first.ID {
		t.Fatalf("unexpected time window: %s", mustJSON(t, byTime))
	}
	if _, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{AfterTime: second.CreatedAt.Format(time.RFC3339Nano), BeforeTime: first.CreatedAt.Format(time.RFC3339Nano)}); err == nil {
		t.Fatal("reversed time range accepted")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE project_dialog_messages SET created_at=CASE id WHEN ? THEN '2026-01-01T00:00:00.1Z' WHEN ? THEN '2026-01-01T00:00:00Z' ELSE created_at END WHERE id IN (?,?)`, first.ID, second.ID, first.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	raw, err = projectHistoryRead(ctx, turn, store, projectHistoryArgs{AfterTime: "2025-12-31T19:00:00-05:00", BeforeTime: "2026-01-01T00:00:00.1Z"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &byTime); err != nil {
		t.Fatal(err)
	}
	timed = byTime["items"].([]any)
	if len(timed) != 1 || timed[0].(map[string]any)["message_id"] != second.ID {
		t.Fatalf("fractional/timezone boundary mismatch: %s", mustJSON(t, byTime))
	}
}

func TestProjectHistoryRedactsBeforePaging(t *testing.T) {
	text := "prefix " + strings.Repeat("x", 47990) + " Bearer abcdefghijklmnop-secret-suffix tail"
	page, next := projectHistoryTextPage(text, 0)
	if strings.Contains(page, "abcdefghijklmnop") || next == 0 {
		t.Fatalf("sensitive text crossed page boundary: next=%d contains_secret=%v", next, strings.Contains(page, "abcdefghijklmnop"))
	}
	continued, _ := projectHistoryTextPage(text, next)
	if strings.Contains(continued, "abcdefghijklmnop") || strings.Contains(continued, "secret-suffix") {
		t.Fatal("continuation exposed a split sensitive token")
	}
	expected, _ := redactRouterReadContent(text)
	if page+continued != expected {
		t.Fatal("concatenated pages do not reproduce the redacted source")
	}
}

func TestProjectHistoryRejectsInvalidCursors(t *testing.T) {
	f := newLCConsumeFixture(t, "history-cursors", false)
	ctx := t.Context()
	userMsg := func(body, client, reply string) ProjectDialogMessageInput {
		return ProjectDialogMessageInput{Body: body, ClientMessageID: client, ReplyID: reply, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"}
	}
	first := f.post(t, userMsg("原始消息", "cursor-first", "cursor-first-reply"))
	if _, err := f.svc.RunProjectDialogTurn(ctx, first, 0); err != nil {
		t.Fatal(err)
	}
	internal := f.post(t, lcDeltaEvent("内部消息", "cursor-internal", "cursor-internal-reply", "worker", "task"))
	other := userMsg("另一个项目", "cursor-other", "cursor-other-reply")
	other.RootID, other.Ref = f.root, f.ref
	other.Ref.ProjectID = "history-cursors-other"
	_, _, err := f.svc.PostProjectDialogMessage(ctx, other)
	must(t, err, "other project")
	other.ClientMessageID, other.ReplyID = "cursor-other-2", "cursor-other-reply-2"
	foreign, _, err := f.svc.PostProjectDialogMessage(ctx, other)
	must(t, err, "other project gap")
	second := f.post(t, userMsg("尚未答复", "cursor-second", "cursor-second-reply"))
	store := f.store(t)
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, Ref: b.Ref, holder: f.rs}
	bad := func(a projectHistoryArgs) {
		t.Helper()
		if _, err := projectHistoryRead(ctx, turn, store, a); err != ErrProjectDialogResultInvalid {
			t.Fatalf("accepted invalid cursor %+v: %v", a, err)
		}
	}
	for _, seq := range []int64{internal.Sequence, foreign.Sequence, second.Sequence + 100} {
		bad(projectHistoryArgs{SnapshotSeq: seq})
		bad(projectHistoryArgs{BeforeSeq: seq, SnapshotSeq: second.Sequence})
	}
	bad(projectHistoryArgs{BeforeSeq: second.Sequence, SnapshotSeq: first.Sequence})
	bad(projectHistoryArgs{MessageID: first.ID, BodyOffset: len([]rune(first.Body))})
	bad(projectHistoryArgs{MessageID: first.ID, BodyOffset: len([]rune(first.Body)) + 1})
	bad(projectHistoryArgs{MessageID: second.ID, AnswerOffset: 1})
	_, err = store.db.ExecContext(ctx, `UPDATE router_reply_ledger SET body=? WHERE reply_id=?`, strings.Repeat("字", 48004), "answer:"+first.ID)
	must(t, err, "long answer")
	for _, offset := range []int{48004, 48005} {
		bad(projectHistoryArgs{MessageID: first.ID, AnswerOffset: offset})
	}
	if _, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{MessageID: first.ID, AnswerOffset: 48000, SnapshotSeq: first.Sequence}); err != nil {
		t.Fatalf("valid offset: %v", err)
	}
	// A response can become visible after the message snapshot was taken. It
	// must be read from the live receipt without moving that snapshot.
	_, err = store.db.ExecContext(ctx, `UPDATE router_reply_ledger SET reply_to_id=? WHERE reply_id=?`, "not-the-request", "answer:"+first.ID)
	must(t, err, "hide unverified answer")
	bad(projectHistoryArgs{MessageID: first.ID, SnapshotSeq: first.Sequence, AnswerOffset: 1})
	f.post(t, userMsg("快照后的新消息", "cursor-later", "cursor-later-reply"))
	_, err = store.db.ExecContext(ctx, `UPDATE router_reply_ledger SET reply_to_id=? WHERE reply_id=?`, first.ReplyID, "answer:"+first.ID)
	must(t, err, "restore late answer")
	late, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{MessageID: first.ID, SnapshotSeq: first.Sequence, AnswerOffset: 48000})
	must(t, err, "read late answer at original snapshot")
	var lateResult struct {
		SnapshotSeq int64 `json:"snapshot_seq"`
		Items       []struct {
			Answer struct {
				Body string `json:"body"`
			} `json:"answer"`
		} `json:"items"`
	}
	must(t, json.Unmarshal([]byte(late), &lateResult), "decode late answer")
	if lateResult.SnapshotSeq != first.Sequence || len(lateResult.Items) != 1 || lateResult.Items[0].Answer.Body != "字字字字" {
		t.Fatalf("late answer at snapshot: %s", late)
	}
	old, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{SnapshotSeq: first.Sequence, BeforeTime: time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)})
	must(t, err, "old visible snapshot")
	var got struct {
		SnapshotSeq int64 `json:"snapshot_seq"`
		Items       []struct {
			MessageID string `json:"message_id"`
		} `json:"items"`
	}
	must(t, json.Unmarshal([]byte(old), &got), "decode snapshot")
	if got.SnapshotSeq != first.Sequence || len(got.Items) != 1 || got.Items[0].MessageID != first.ID {
		t.Fatalf("old snapshot moved: %s", old)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET binding_version=binding_version+1 WHERE request_id=?`, "dialog:"+second.ID)
	must(t, err, "hide snapshot")
	bad(projectHistoryArgs{SnapshotSeq: second.Sequence})
	bad(projectHistoryArgs{BeforeSeq: second.Sequence})
	if _, err := projectHistoryRead(ctx, turn, store, projectHistoryArgs{SnapshotSeq: first.Sequence}); err != nil {
		t.Fatalf("visible old snapshot rejected: %v", err)
	}
}
