package kanban

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectCloseoutEvidence(t *testing.T) {
	f := newCompletionFixture(t, nil)
	root := f.root.RootPath
	nodeRoot := t.TempDir()
	other := t.TempDir()
	must(t, os.WriteFile(filepath.Join(root, "root.txt"), []byte("ok"), 0600), "root file")
	must(t, os.WriteFile(filepath.Join(nodeRoot, "node.txt"), []byte("ok"), 0600), "node file")
	must(t, os.WriteFile(filepath.Join(other, "outside.txt"), []byte("ok"), 0600), "outside file")
	must(t, os.Mkdir(filepath.Join(nodeRoot, "directory"), 0700), "directory")
	must(t, os.Symlink(other, filepath.Join(nodeRoot, "escape")), "directory symlink")
	must(t, os.Symlink(filepath.Join(nodeRoot, "node.txt"), filepath.Join(nodeRoot, "link.txt")), "file symlink")
	f.addAttempt(t, "build", RunflowNodeSuccess, nil, nodeRoot)
	cases := []struct {
		name, node, ref string
		valid           bool
	}{
		{"root file", "", "root.txt", true},
		{"node file", "build", "node.txt", true},
		{"node absolute", "build", filepath.Join(nodeRoot, "node.txt"), true},
		{"missing", "build", "missing.txt", false},
		{"unknown node", "unknown", "root.txt", false},
		{"other root", "build", filepath.Join(root, "root.txt"), false},
		{"node cannot borrow root", "build", "root.txt", false},
		{"absolute without node", "", filepath.Join(root, "root.txt"), false},
		{"parent escape", "build", "../outside.txt", false},
		{"external directory link", "build", "escape/outside.txt", false},
		{"file link", "build", "link.txt", false},
		{"directory", "build", "directory", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateProjectAcceptanceEvidence(context.Background(), f.svc, f.store, f.task, f.run, []AcceptanceItemInput{{NodeID: tc.node, Text: "evidence", EvidenceClass: AcceptanceArtifact, EvidenceRef: tc.ref}})
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, err=%v", tc.valid, err)
			}
		})
	}
	t.Run("project root with task worktree", func(t *testing.T) {
		task := f.task
		task.WorktreePath = nodeRoot
		err := validateProjectAcceptanceEvidence(context.Background(), f.svc, f.store, task, f.run, []AcceptanceItemInput{{EvidenceClass: AcceptanceArtifact, EvidenceRef: "root.txt"}})
		if err != nil {
			t.Fatalf("project root evidence rejected: %v", err)
		}
	})
	t.Run("non artifact", func(t *testing.T) {
		err := validateProjectAcceptanceEvidence(context.Background(), f.svc, f.store, f.task, f.run, []AcceptanceItemInput{{EvidenceClass: AcceptanceSelfReport}})
		if err == nil {
			t.Fatal("self report accepted")
		}
	})
	t.Run("declared missing node worktree", func(t *testing.T) {
		f.addAttempt(t, "build", RunflowNodeSuccess, nil, filepath.Join(other, "missing"))
		err := validateProjectAcceptanceEvidence(context.Background(), f.svc, f.store, f.task, f.run, []AcceptanceItemInput{{NodeID: "build", EvidenceClass: AcceptanceArtifact, EvidenceRef: "root.txt"}})
		if err == nil {
			t.Fatal("missing worktree accepted")
		}
	})
}
