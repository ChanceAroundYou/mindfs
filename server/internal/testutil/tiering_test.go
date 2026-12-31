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
		"@bash scripts/test.sh full",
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
		"full)",
		"GO=\"$GO\" python3 scripts/test_mindfs.py full",
		"\"$GO\" test \"${pkgs[@]}\"",
		"MINDFS_TEST_SLOW_PKGS",
		"internal/" + "mindfs",
		"fast)",
		"mindfs)",
		"mindfs-sharded)",
		"scripts/test_mindfs.py full",
		"changed)",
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
	cmd := exec.Command(python, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_mindfs_test.py")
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
git() {
  case "$1" in
    diff) printf '%s\n' server/example/unit_test.go "${EXTRA_GO:-}" ;;
    ls-files) return 0 ;;
    *) return 1 ;;
  esac
}
fake_go() {
  if [[ "$1" == list && "$2" == ./server/example ]]; then
    echo mindfs/server/example
    return
  elif [[ "$1" == list && "$2" == -f ]]; then
    printf '%s\n' mindfs/server/example 'mindfs/app mindfs/server/example' a b c
    return
  fi
  echo "$@" >&3
  if [[ "$1" == list ]]; then
    printf '%s\n' mindfs/cli 'mindfs/server/internal/'mindfs mindfs/server/internal/api
    return "${LIST_STATUS:-0}"
  fi
}
python3() { echo "$@" >&3; }
export -f fake_go git python3
MINDFS_ROOT="$PWD" EXTRA_GO="$2" GO=fake_go MINDFS_TEST_SLOW_PKGS=internal/mindfs bash scripts/test.sh "$1" HEAD 3>&1
`
	for _, tc := range []struct{ tier, extra, want string }{
		{"fast", "", "list ./...\ntest mindfs/cli mindfs/server/internal/api"},
		{"mindfs", "", "test ./server/internal/mindfs/"},
		{"full", "", "scripts/test_mindfs.py full"},
		{"changed", "", "test mindfs/server/example"},
		{"changed", "server/example/logic.go", "test mindfs/app mindfs/server/example"},
	} {
		cmd := exec.Command("bash", "-c", stub, "test", tc.tier, tc.extra)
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

// S12 只认该组实际执行的顶层 PASS，不接受仅列出用例、子测试或跳过。
func TestRouterS12RequiresPassedScenarios(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash unavailable")
	}
	script, err := os.ReadFile("../../../scripts/router-s12-acceptance.sh")
	if err != nil {
		t.Fatal(err)
	}
	defs, _, ok := strings.Cut(string(script), "\nrun_go mindfs-acceptance ")
	start := strings.Index(defs, "run_step() {")
	if !ok || start < 0 {
		t.Fatal("missing mindfs acceptance step")
	}
	// 只加载函数，替代 go 命令，不运行验收脚本后续的构建与隔离实例。
	for _, tc := range []struct {
		line string
		pass bool
	}{
		{"--- PASS: TestOne (0.01s)", true},
		{"--- SKIP: TestOne (0.00s)", false},
		{"    --- PASS: TestOne/child (0.00s)", false},
		{"--- PASS: TestOneMore (0.00s)", false},
	} {
		cmd := exec.Command("bash", "-c", "set -euo pipefail\nLOG_DIR=$TMPDIR\n"+defs[start:]+`
go() { echo "$RESULT"; }
run_go trial ./example normal TestOne
`)
		cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "RESULT="+tc.line)
		output, err := cmd.CombinedOutput()
		if (err == nil) != tc.pass || (!tc.pass && !strings.Contains(string(output), "missing PASS for TestOne")) {
			t.Errorf("%q: %v, %s", tc.line, err, output)
		}
	}
}
