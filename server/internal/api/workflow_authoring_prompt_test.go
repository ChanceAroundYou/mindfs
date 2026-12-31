package api

import (
	"strings"
	"testing"

	"mindfs/server/internal/mindfs"
)

func TestBuildWorkflowAuthoringPromptTeachesLoopInnerScope(t *testing.T) {
	graph := mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "loop1", Kind: mindfs.NodeKindLoop}}}
	prompt := buildWorkflowAuthoringPrompt("run", "3", graph, "在 loop 内部加节点", "")
	if !strings.Contains(prompt, "parent_id") {
		t.Fatalf("prompt does not teach loop inner scoping:\n%s", prompt)
	}
}
