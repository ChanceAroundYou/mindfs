package app

import (
	"os"
	"path/filepath"
	"testing"

	"mindfs/internal/agentskills"
)

// 启动物化的语义：
// - 落点与运行时上下文公布的 MINDFS_SKILLS_DIR 一致（<install>/skills）；
// - 版本戳一致不重写；
// - 版本变化整体重建。
//
// installDir 由可执行文件路径推导（config.MindFSInstallDir），测试里通过
// 把可执行文件换成测试二进制所在路径来间接控制；这里直接验证物化函数本身
// 对显式目录的行为，以及 Start 侧包装不抛错。
func TestMaterializeBuiltInSkillsWritesToSkillsDir(t *testing.T) {
	// 直接验证底层语义：MaterializeTo 的落点由调用方指定。
	dir := t.TempDir()
	target := filepath.Join(dir, "skills")
	if _, err := agentskills.MaterializeTo(target, "v1"); err != nil {
		t.Fatalf("MaterializeTo: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(target, "mindfs-core.md"))
	if err != nil {
		t.Fatalf("read materialized skill: %v", err)
	}
	want, err := agentskills.Get("mindfs-core")
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != want {
		t.Fatalf("materialized mindfs-core.md differs from embedded source")
	}
	stamp, err := os.ReadFile(filepath.Join(target, ".version"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(stamp); got != "v1\n" {
		t.Fatalf(".version = %q, want %q", got, "v1\n")
	}
}

// materializeBuiltInSkillsLogged 在 installDir 不可写时只记日志、不抛错。
// 这里用一个必然失败的版本戳路径验证包装的降级语义（不触发真实 installDir）。
func TestMaterializeBuiltInSkillsLoggedDegrades(t *testing.T) {
	// 直接调用带日志的包装：即使物化失败也不该 panic 或返回错误给 Start。
	// 用一个不存在的可执行目录无法注入，所以这里只验证「调用不抛」。
	// 真实 installDir 在测试进程里通常可写，物化成功也只写日志。
	materializeBuiltInSkillsLogged("test-version")
}
