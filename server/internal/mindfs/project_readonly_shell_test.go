package mindfs

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestProjectReadOnlyShell(t *testing.T) {
	f := newLCReadFixture(t)
	spec := f.env.projectReadOnlyShell()
	if spec.Class != RouterToolRead || spec.Mutability != RouterToolReadOnly {
		t.Fatal("shell must be read only")
	}
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"ls", "docs"}, "guide.md"},
		{[]string{"cat", "docs/guide.md"}, "Second line."},
		{[]string{"head", "-n", "1", "docs/guide.md"}, "Hello authorized boundary"},
		{[]string{"tail", "-n", "1", "docs/guide.md"}, "Second line."},
		{[]string{"wc", "-l", "docs/guide.md"}, `"lines":2`},
		{[]string{"rg", "Second line.", "docs"}, "guide.md"},
		{[]string{"git", "status"}, `"head"`},
		{[]string{"git", "log"}, `"commits"`},
	} {
		raw, _ := json.Marshal(map[string]any{"argv": tc.argv})
		got, err := spec.Handler(t.Context(), raw)
		if err != nil || !strings.Contains(got, tc.want) {
			t.Errorf("%v: %v %s", tc.argv, err, got)
		}
	}
	for _, argv := range [][]string{nil, {"sh", "-c", "pwd"}, {"git", "push"}, {"git", "log", "--format=%B"}, {"git", "show", "HEAD"}, {"cat", ".env"}, {"cat", ".worktree/task-a/docs/guide.md"}, {"wc", "-l", "../docs/guide.md"}, {"git", "diff", ".git/config"}, {"ls", "/tmp"}, {"head", "-n", "0", "docs/guide.md"}, {"cat", "docs/guide.md", ">", "out"}, {"ls", "docs", "|", "wc"}, {"git", "-c", "config", "status"}, {"tail", "-n", "9999", "docs/guide.md"}} {
		raw, _ := json.Marshal(map[string]any{"argv": argv})
		if got, err := spec.Handler(t.Context(), raw); err == nil || got != "" {
			t.Errorf("accepted %v", argv)
		}
	}
}
