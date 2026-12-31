package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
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
