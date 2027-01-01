package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOwnerEvidenceReportsUntrackedTaskRootWithoutReadingThroughIt(t *testing.T) {
	f := ownerFixture(t, "")
	path := filepath.Join(f.store.root.RootPath, "helper.go")
	if err := os.WriteFile(path, []byte("uncommitted proof"), 0600); err != nil {
		t.Fatal(err)
	}
	baseline, err := CaptureProjectDeliveryBaseline(t.Context(), f.store.root.RootPath)
	if err != nil || !baseline.Git || !baseline.Dirty {
		t.Fatalf("fixture did not produce a dirty Git root: %+v %v", baseline, err)
	}
	var got string
	var gotErr error
	f.seq++
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			args, _ := json.Marshal(map[string]any{"view": "owner_evidence", "task": f.tasks["task-a"], "run_id": f.runID})
			got, gotErr = tool.Handler(ctx, args)
			return nil
		}
		return errors.New("missing project_inspect")
	}
	f.postAndServe(t, "dirty-owner-evidence", "inspect dirty task root")
	if got != "" || gotErr == nil || !strings.Contains(gotErr.Error(), "uncommitted or untracked changes") || !strings.Contains(gotErr.Error(), "project_review(delivery_files=...)") || !strings.Contains(gotErr.Error(), "do not replay an existing review") {
		t.Fatalf("dirty root inspection: output=%q err=%v", got, gotErr)
	}
	for _, private := range []string{f.store.root.RootPath, "helper.go", "git status"} {
		if strings.Contains(gotErr.Error(), private) {
			t.Fatalf("error disclosed %q: %v", private, gotErr)
		}
	}
}

func TestOwnerRunNodeWorktreeCluesAreRegistrationLeads(t *testing.T) {
	f := newCompletionFixture(t, nil)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "not-a-worktree")
	nodes := []RunflowNode{
		{ID: "node-current", RunID: f.run.ID, NodeID: "build", Status: RunflowNodeCancelled,
			WorktreeID: "wt-current", WorktreePath: path, WorktreeBranch: "node-branch"},
		{ID: "node-old", RunID: "old-run", NodeID: "old", Status: RunflowNodeSuccess, WorktreeID: "wt-old"},
	}
	if _, err := f.store.UpsertWorktreeEntry(ctx, WorktreeEntry{
		TaskID: f.task.ID, RootID: f.task.RootID, WorktreeID: "wt-current", Branch: "node-branch",
		Path: path, RunflowNodeID: "node-current", State: WorktreeStateNeedsUser,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := ownerRunNodeWorktreeClues(ctx, f.store, f.task, f.run, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["worktree_id"] != "wt-current" || got[0]["node_id"] != "node-current" ||
		got[0]["status"] != RunflowNodeCancelled || got[0]["branch"] != "node-branch" ||
		got[0]["worktree_status"] != WorktreeStateNeedsUser || got[0]["registration"] != "matched" ||
		got[0]["commit"] != nil || got[0]["commit_status"] != "not_checked_non_active" {
		t.Fatalf("unexpected worktree clue: %#v", got)
	}
	if got[0]["accepted"] != nil || got[0]["snapshot"] != nil {
		t.Fatalf("registration clue was promoted to delivery evidence: %#v", got[0])
	}
}

func TestOwnerRunNodeWorktreeCluesFlagBadOwnerBinding(t *testing.T) {
	f := newCompletionFixture(t, nil)
	nodes := []RunflowNode{{ID: "node-current", RunID: f.run.ID, NodeID: "build", Status: RunflowNodeSuccess, WorktreeID: "wt-current"}}
	if _, err := f.store.UpsertWorktreeEntry(t.Context(), WorktreeEntry{
		TaskID: f.task.ID, RootID: f.task.RootID, WorktreeID: "wt-current", Branch: "node-branch",
		Path: filepath.Join(t.TempDir(), "tree"), RunflowNodeID: "different-node", State: WorktreeStateClosed,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := ownerRunNodeWorktreeClues(t.Context(), f.store, f.task, f.run, nodes)
	if err != nil || len(got) != 1 || got[0]["registration"] != "invalid_or_missing" || got[0]["branch"] != nil || got[0]["commit"] != nil {
		t.Fatalf("invalid owner binding was trusted: %#v, %v", got, err)
	}
}

func TestOwnerRunNodeWorktreeCluesDoNotInspectOutsideRoot(t *testing.T) {
	f := newCompletionFixture(t, nil)
	node := RunflowNode{ID: "node-current", RunID: f.run.ID, NodeID: "build", Status: RunflowNodeRunning,
		WorktreeID: "wt-outside", WorktreePath: "/etc", WorktreeBranch: "outside-branch"}
	if _, err := f.store.UpsertWorktreeEntry(t.Context(), WorktreeEntry{
		TaskID: f.task.ID, RootID: f.task.RootID, WorktreeID: node.WorktreeID, Branch: node.WorktreeBranch,
		Path: node.WorktreePath, RunflowNodeID: node.ID, State: WorktreeStateActive,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := ownerRunNodeWorktreeClues(t.Context(), f.store, f.task, f.run, []RunflowNode{node})
	if err != nil || len(got) != 1 || got[0]["registration"] != "invalid_or_unreadable" || got[0]["commit"] != nil {
		t.Fatalf("outside-root path was inspected: %#v, %v", got, err)
	}
}

func TestOwnerEvidenceKeepsLargeReportFromBlockingOtherEvidence(t *testing.T) {
	f := ownerFixture(t, "context deadline exceeded")
	tieredGitCommit(t, f.store.root.RootPath, "report.md", strings.Repeat("old log line\n", 24000))
	view := ownerInspect(t, f)
	content := view["content"].(string)
	if view["document_notice"] == nil || !strings.Contains(content, "main.go") || !strings.Contains(content, "omitted_documents") ||
		!strings.Contains(content, "report.md") || !strings.Contains(strings.TrimSpace(strings.Join(anyStrings(view["policy_questions"]), ",")), "long_document_requires_targeted_read") {
		t.Fatalf("large report blocked or was silently treated as reviewed: %s", content)
	}
}

func anyStrings(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestOwnerEvidencePatchPreservesDeletionAndLiteralNames(t *testing.T) {
	dir := t.TempDir()
	tieredGitDocs(t, dir)
	git := func(args ...string) string {
		t.Helper()
		out, err := ownerGitOutput(t.Context(), dir, args...)
		must(t, err, "git %v", args)
		return strings.TrimSpace(string(out))
	}
	base := git("rev-parse", "HEAD")
	git("rm", "notes.md")
	for name, text := range map[string]string{
		"[ab].md": strings.Repeat("large log\n", 220000),
		"a.md":    "small report\n",
		"main.go": "package example\n",
	} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0600), "write")
		git("--literal-pathspecs", "add", "-f", "--", name)
	}
	git("commit", "-m", "mixed delivery")
	ev := ownerEvidence{fork: base, baseline: ProjectDeliveryBaseline{Commit: git("rev-parse", "HEAD")}}
	diff, err := ev.readPatch(t.Context(), &routerReadTarget{root: dir})
	must(t, err, "read mixed patch")
	if !strings.Contains(diff, "-# 交付说明") || !strings.Contains(diff, "+package example") ||
		strings.Count(diff, "+small report") != 1 || strings.Contains(diff, "large log") ||
		len(ev.omittedDocuments) != 1 || ev.omittedDocuments[0] != "[ab].md" ||
		!slices.Contains(ev.policy, "deleted_file") || !slices.Contains(ev.policy, "long_document_requires_targeted_read") {
		t.Fatalf("unexpected patch %.500s, omitted %v, policy %v", diff, ev.omittedDocuments, ev.policy)
	}
}
