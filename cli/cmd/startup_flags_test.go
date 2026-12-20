package main

import (
	"flag"
	"testing"
)

// workflow-parallel-branches 的缺省必须是开（2026-12-14 自由度改造）：
// 只读分支并发是安全默认，显式 flag / config 仍可关回串行。
func TestWorkflowParallelBranchesDefaultsOn(t *testing.T) {
	f := flag.Lookup("workflow-parallel-branches")
	if f == nil {
		t.Fatal("workflow-parallel-branches flag is not registered")
	}
	if f.DefValue != "true" {
		t.Fatalf("workflow-parallel-branches default = %q, want true", f.DefValue)
	}
}
