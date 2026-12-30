package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 钉住测试分层门禁的接线：Makefile 三档 target 与 scripts/test.sh 的慢包默认 / 档位。
// 上游合并若把 Makefile 或 scripts/test.sh 覆盖回去，这里会变红——这就是它能当
// docs/upstream-customizations.yaml 里 groups[].tests 的原因。
func TestTestTieringWiring(t *testing.T) {
	root := filepath.Join("..", "..", "..")

	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("读 Makefile: %v", err)
	}
	mk := string(makefile)
	for _, want := range []string{
		"test-fast:",
		"test-kanban:",
		"test-kanban-sharded:",
		"test-changed:",
		// 全量门禁必须仍是 `go test ./...`，分层不能悄悄降级发布保护。
		"$(GO) test ./...",
	} {
		if !strings.Contains(mk, want) {
			t.Errorf("Makefile 缺少 %q（测试分层 target 被覆盖或删掉了）", want)
		}
	}

	script, err := os.ReadFile(filepath.Join(root, "scripts", "test.sh"))
	if err != nil {
		t.Fatalf("读 scripts/test.sh: %v", err)
	}
	sh := string(script)
	for _, want := range []string{
		"MINDFS_TEST_SLOW_PKGS",
		"internal/kanban",
		"fast)",
		"kanban)",
		"kanban-sharded)",
		"changed)",
		"full)",
		// test-changed 要含反向依赖，影响面过大时退回全量。
		"反向依赖",
		".Deps",
		"退回全量",
	} {
		if !strings.Contains(sh, want) {
			t.Errorf("scripts/test.sh 缺少 %q（分层入口被覆盖或删掉了）", want)
		}
	}
}

// 分组器必须拒绝漏跑、重复和失败；使用小型纯内存用例，不启动业务服务。
func TestShardedRunnerContracts(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	root := filepath.Join("..", "..", "..")
	cmd := exec.Command(python, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_shards_test.py")
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sharded runner contracts: %v\n%s", err, output)
	}
}
