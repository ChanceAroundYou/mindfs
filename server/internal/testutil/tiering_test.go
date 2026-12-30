package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 钉住测试分层门禁的接线：Makefile 的测试 target 与 scripts/test.sh 的慢包默认 / 档位。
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
		"test-mindfs:",
		"test-mindfs-sharded:",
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
		"mindfs|kanban)",
		"mindfs-sharded|kanban-sharded)",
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

// 用假 Go 命令核对实际传参，不重复编译业务包。
func TestMindfsTestSelection(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash unavailable")
	}
	const stub = `
fake_go() {
  echo "$@" >&3
  if [[ "$1" == list ]]; then
    printf '%s\n' mindfs/cli mindfs/server/internal/kanban mindfs/server/internal/api
    return "${LIST_STATUS:-0}"
  fi
}
export -f fake_go
GO=fake_go MINDFS_TEST_SLOW_PKGS=internal/kanban bash scripts/test.sh "$1" 3>&1
`
	for _, tc := range []struct{ tier, want string }{
		{"fast", "list ./...\ntest mindfs/cli mindfs/server/internal/api"},
		{"mindfs", "test ./server/internal/kanban/"},
		{"kanban", "test ./server/internal/kanban/"},
		{"full", "test ./..."},
	} {
		cmd := exec.Command("bash", "-c", stub, "test", tc.tier)
		cmd.Dir = "../../.."
		if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != tc.want {
			t.Errorf("%s: got %q, %v, want %q", tc.tier, out, err, tc.want)
		}
	}
	cmd := exec.Command("bash", "-c", stub, "test", "fast")
	cmd.Dir = "../../.."
	cmd.Env = append(os.Environ(), "LIST_STATUS=1")
	if out, err := cmd.Output(); err == nil || strings.Contains(string(out), "test ") {
		t.Errorf("partial go list output accepted: %q, %v", out, err)
	}
}
