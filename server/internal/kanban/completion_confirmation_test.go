package kanban

import (
	"context"
	"strings"
	"testing"
)

// 用户确认必须是可持久化的证据，而不是聊天记录：确认入口写入后，完成门下次
// 求值必须把对应的 needs_user 缺口当成已确认，而不是继续把任务卡在 waiting_user。
func TestCompletionConfirmationPersistsAndSatisfiesGate(t *testing.T) {
	ctx := context.Background()

	t.Run("implicit unverified node", func(t *testing.T) {
		f := newCompletionFixture(t, nodeDoneContract())
		f.addAttempt(t, "build", NodeRunSuccess, map[string]any{
			"outcome": "done", "unverified": true,
		}, "")

		before := f.evaluate(t)
		item := completionItem(t, before, "build-done")
		if item.Pass || !item.NeedsUser {
			t.Fatalf("before confirmation item = %+v, want needs_user gap", item)
		}
		if before.Passed || !before.NeedsUser {
			t.Fatalf("before confirmation report passed=%v needs_user=%v, want blocked on user", before.Passed, before.NeedsUser)
		}

		if _, err := f.svc.ConfirmCompletion(ctx, f.root.ID, f.task.ID, []string{"build-done"}, "我核对过产物"); err != nil {
			t.Fatalf("ConfirmCompletion: %v", err)
		}

		stored, err := f.store.ListCompletionConfirmations(ctx, f.task.ID, f.run.ID)
		if err != nil {
			t.Fatalf("ListCompletionConfirmations: %v", err)
		}
		if len(stored) != 1 || stored[0].ItemID != "build-done" || stored[0].Note != "我核对过产物" {
			t.Fatalf("stored confirmations = %+v, want one build-done row with note", stored)
		}

		after := f.evaluate(t)
		item = completionItem(t, after, "build-done")
		if !item.Pass || item.NeedsUser {
			t.Fatalf("after confirmation item = %+v, want pass", item)
		}
		if !after.Passed || after.NeedsUser {
			t.Fatalf("after confirmation report passed=%v needs_user=%v, want pass", after.Passed, after.NeedsUser)
		}
	})

	t.Run("hard failure cannot be confirmed away", func(t *testing.T) {
		f := newCompletionFixture(t, nodeDoneContract())
		f.addAttempt(t, "build", NodeRunSuccess, map[string]any{"outcome": "failed"}, "")

		if _, err := f.svc.ConfirmCompletion(ctx, f.root.ID, f.task.ID, []string{"build-done"}, "我确认过"); err == nil {
			t.Fatal("ConfirmCompletion accepted a hard failure; user confirmation must not override real evidence")
		}
		stored, err := f.store.ListCompletionConfirmations(ctx, f.task.ID, f.run.ID)
		if err != nil {
			t.Fatalf("ListCompletionConfirmations: %v", err)
		}
		if len(stored) != 0 {
			t.Fatalf("stored confirmations = %+v, want none for a hard failure", stored)
		}
	})
}

// user_confirmed 是第四种证据类：它永远等用户确认，确认后由完成门放行。
func TestAcceptanceUserConfirmedClassRequiresConfirmation(t *testing.T) {
	ctx := context.Background()
	f := newCompletionFixture(t, nil)
	f.addAttempt(t, "build", NodeRunSuccess, map[string]any{"outcome": "done"}, "")

	items, err := f.store.ReplaceAcceptanceItems(ctx, f.task.ID, f.run.ID, []AcceptanceItemInput{{
		Text:          "人工核对发布说明",
		EvidenceClass: AcceptanceUserConfirmed,
	}})
	if err != nil {
		t.Fatalf("ReplaceAcceptanceItems: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("acceptance items = %+v, want one", items)
	}

	before := f.evaluate(t)
	item := completionItem(t, before, items[0].ID)
	if item.Pass || !item.NeedsUser {
		t.Fatalf("acceptance item = %+v, want needs_user gap", item)
	}
	if before.Passed || !before.NeedsUser {
		t.Fatalf("report passed=%v needs_user=%v, want blocked on user", before.Passed, before.NeedsUser)
	}

	after, err := f.svc.ConfirmCompletion(ctx, f.root.ID, f.task.ID, []string{items[0].ID}, "已人工核对")
	if err != nil {
		t.Fatalf("ConfirmCompletion: %v", err)
	}
	item = completionItem(t, after, items[0].ID)
	if !item.Pass || item.NeedsUser {
		t.Fatalf("confirmed acceptance item = %+v, want pass", item)
	}
	if !after.Passed || after.NeedsUser {
		t.Fatalf("confirmed report passed=%v needs_user=%v, want pass", after.Passed, after.NeedsUser)
	}
	if item.EvidenceClass != string(AcceptanceUserConfirmed) {
		t.Fatalf("evidence class = %q, want %q", item.EvidenceClass, AcceptanceUserConfirmed)
	}
	if !strings.Contains(item.Detail, "用户已确认") {
		t.Fatalf("detail = %q, want it to record the user confirmation", item.Detail)
	}
}
