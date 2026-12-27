package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectCompletionItems(t *testing.T) {
	ctx := context.Background()
	f := newLCCloseout(t)
	task, err := f.store.GetTask(ctx, f.tasks["task-a"])
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := f.svc.runflowForTask(ctx, f.store, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := ProjectDeliveryBaseline{Git: true, DeliveryFiles: `["result.txt"]`}
	items, err := projectCompletionItems(ctx, f.store, task, run, base, "passed")
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %+v", err, items)
	}
	stamp, err := projectCompletionItemsHash(ctx, f.svc, f.store, task, run, items)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.store.root.RootPath, "result.txt"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := projectCompletionItemsHash(ctx, f.svc, f.store, task, run, items)
	if err != nil || next == stamp {
		t.Fatal("file change not bound", err)
	}
	if _, err = projectCompletionItems(ctx, f.store, task, run, ProjectDeliveryBaseline{Git: true}, "passed"); err == nil {
		t.Fatal("missing reviewed scope accepted")
	}
	if !projectCompletionScopeMatches(items, base) {
		t.Fatal("matching scope rejected")
	}
	items[0].EvidenceRef = "other"
	if projectCompletionScopeMatches(items, base) {
		t.Fatal("unreviewed file accepted")
	}
}

func TestProjectCompletionItemsInsertOnlyIfEmpty(t *testing.T) {
	ctx := context.Background()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	original := []AcceptanceItemInput{{Text: "manual", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.txt"}}
	if _, err := f.store.ReplaceAcceptanceItems(ctx, id, f.runID, original); err != nil {
		t.Fatal(err)
	}
	inserted, err := f.store.insertAcceptanceItemsIfEmpty(ctx, id, f.runID, []AcceptanceItemInput{{Text: "auto", EvidenceClass: AcceptanceArtifact, EvidenceRef: "other"}})
	if err != nil || inserted {
		t.Fatalf("%v %v", inserted, err)
	}
	saved, err := f.store.ListAcceptanceItems(ctx, id, f.runID)
	if err != nil || len(saved) != 1 || saved[0].Text != "manual" {
		t.Fatalf("%+v %v", saved, err)
	}
}

func TestProjectCompletionCannotOverwriteEditedEvidence(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	id := f.tasks["task-a"]
	items := []AcceptanceItemInput{{Text: "manual", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.txt"}, {Text: "next", EvidenceClass: AcceptanceArtifact, EvidenceRef: "second.txt"}}
	prior, err := f.store.ReplaceAcceptanceItems(ctx, id, f.runID, items[:1])
	must(t, err, "old")
	updated := items[0]
	updated.Text = "edited"
	_, err = f.store.ReplaceAcceptanceItems(ctx, id, f.runID, []AcceptanceItemInput{updated})
	must(t, err, "edit")
	if err = f.store.extendProjectAcceptance(ctx, id, f.runID, prior, items); err == nil {
		t.Fatal("accepted stale evidence")
	}
	saved, err := f.store.ListAcceptanceItems(ctx, id, f.runID)
	must(t, err, "read back")
	if len(saved) != 1 || saved[0].Text != "edited" {
		t.Fatalf("manual evidence overwritten %+v", saved)
	}
}
