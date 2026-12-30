package agentskills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 内嵌 Skill 套件的钉住项：
// - 四个角色入口，必须存在、非空、≤120 行；
// - frontmatter 必须带 name 与 description；
// - 文档里不得硬编码回环地址，也不得写裸 /api/ 调用示例（CLI 是唯一支持面）。
func TestEmbeddedSkillsAllPresentAndBounded(t *testing.T) {
	skills := List()
	if len(skills) != 4 {
		t.Fatalf("List() = %d skills, want 4", len(skills))
	}
	want := map[string]bool{
		"mindfs-core": false, "mindfs-controller": false, "mindfs-worker": false, "mindfs-project-router": false,
	}
	for _, meta := range skills {
		if _, ok := want[meta.Name]; !ok {
			t.Fatalf("unexpected skill %q", meta.Name)
		}
		want[meta.Name] = true
		if strings.TrimSpace(meta.Description) == "" {
			t.Fatalf("skill %q has empty description", meta.Name)
		}
		body, err := Get(meta.Name)
		if err != nil {
			t.Fatalf("Get(%q): %v", meta.Name, err)
		}
		if lines := strings.Count(strings.TrimSuffix(body, "\n"), "\n") + 1; lines > 120 {
			t.Fatalf("skill %q has %d lines, want <= 120", meta.Name, lines)
		}
		if !strings.HasPrefix(body, "---\n") {
			t.Fatalf("skill %q missing frontmatter opener", meta.Name)
		}
		fm := strings.SplitN(body, "---\n", 3)
		if len(fm) < 3 {
			t.Fatalf("skill %q missing frontmatter close", meta.Name)
		}
		if !strings.Contains(fm[1], "name: "+meta.Name) {
			t.Fatalf("skill %q frontmatter name mismatch:\n%s", meta.Name, fm[1])
		}
		if !strings.Contains(fm[1], "description:") {
			t.Fatalf("skill %q frontmatter missing description", meta.Name)
		}
		for _, banned := range []string{"127.0.0.1", "localhost:", "curl /api/", "curl -X", "POST /api/", "GET /api/"} {
			if strings.Contains(body, banned) {
				t.Fatalf("skill %q contains banned literal %q", meta.Name, banned)
			}
		}
	}
	for name, seen := range want {
		if !seen {
			t.Fatalf("skill %q missing from List()", name)
		}
	}
}

func TestGetUnknownSkill(t *testing.T) {
	if _, err := Get("nope"); err == nil {
		t.Fatal("Get(nope) = nil, want error")
	}
}

// Skill 必须与最终生命周期语义一致：任务只有 pending/running/success/cancelled，
// 取消与完成分开处理；提问与审批统一为 PendingAsk。
// 丢掉这段说明会让 agent 把 cancel 当成「暂停」用，或试图代答审批。
func TestEmbeddedSkillDescribesLifecycleSemantics(t *testing.T) {
	body, err := Get("mindfs-core")
	if err != nil {
		t.Fatalf("Get(mindfs-core): %v", err)
	}
	for _, want := range []string{
		"pending / running / success / cancelled",
		"`cancel`",
		"高风险", "project_disposition", "mindfs-controller", "mindfs-worker",
		"PendingAsk",
		"`--wait`、`--timeout` 只属于 `mindfs session send`",
		"**任务归档**",
		"**任务列表可见性**",
		"`--operator-stdin <主账户名>`",
		"`task_archive` / `task_unarchive`",
		"`archived=only`",
		"工作台 overview 始终隐藏已归档",
		"project_archive_task",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("mindfs-core 缺少生命周期说明 %q", want)
		}
	}
	for _, gone := range []string{"worker 彻底免审批", "任何变更（含调度", "router_unarchive_task", "交任务 Router", "`pause` 打断在飞回合", "mindfs task gate", "cli:<user>", "需要结果时加 `--wait`"} {
		if strings.Contains(body, gone) {
			t.Fatalf("mindfs-core 仍引用已删除的语义 %q", gone)
		}
	}
}

// Materialize 的原子性与版本语义：
// - 首次物化写全部 Skill 文件 + .version；
// - 同版本重复物化不重写（mtime 不变）；
// - 版本变化时覆盖；
// - 残留的旧文件必须被清掉（物化目录是二进制的专属投影）。
func TestMaterializeWritesAndUpdatesOnVersionChange(t *testing.T) {
	dir := t.TempDir()

	out, err := Materialize(dir, "v1")
	if err != nil {
		t.Fatalf("Materialize v1: %v", err)
	}
	assertMaterialized(t, out, "v1")
	firstStamp := stampModTime(t, out)

	// 同版本：不重写。
	out2, err := Materialize(dir, "v1")
	if err != nil {
		t.Fatalf("Materialize v1 again: %v", err)
	}
	if got := stampModTime(t, out2); !got.Equal(firstStamp) {
		t.Fatalf("same-version Materialize rewrote .version: %v -> %v", firstStamp, got)
	}

	// 版本变化：覆盖，且清掉上一版残留文件。
	stale := filepath.Join(out, "stale-skill.md")
	if err := os.WriteFile(stale, []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out3, err := Materialize(dir, "v2")
	if err != nil {
		t.Fatalf("Materialize v2: %v", err)
	}
	assertMaterialized(t, out3, "v2")
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale file survived version bump: %v", err)
	}
}

func assertMaterialized(t *testing.T, dir, wantVersion string) {
	t.Helper()
	if _, err := os.ReadFile(filepath.Join(dir, ".version")); err != nil {
		t.Fatalf("read .version: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, ".version"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != wantVersion {
		t.Fatalf(".version = %q, want %q", strings.TrimSpace(string(got)), wantVersion)
	}
	for _, meta := range List() {
		path := filepath.Join(dir, meta.Name+".md")
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		want, err := Get(meta.Name)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != want {
			t.Fatalf("materialized %s differs from embedded source", path)
		}
	}
}

func stampModTime(t *testing.T, dir string) time.Time {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, ".version"))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

func TestMaterializeToExplicitTarget(t *testing.T) {
	// MaterializeTo 的落点由调用方指定（守护进程要把它对齐到公布的 SkillsDir）。
	dir := t.TempDir()
	target := filepath.Join(dir, "skills", "mindfs")
	out, err := MaterializeTo(target, "v1")
	if err != nil {
		t.Fatalf("MaterializeTo: %v", err)
	}
	if out != target {
		t.Fatalf("out = %q, want %q", out, target)
	}
	assertMaterialized(t, target, "v1")
	if _, err := MaterializeTo(target, "v2"); err != nil {
		t.Fatalf("MaterializeTo v2: %v", err)
	}
	assertMaterialized(t, target, "v2")
}

// SyncToHarnessDirs 把物化目录复制到各 harness 的发现目录；目标不可写时跳过而不是失败。
func TestSyncToHarnessDirsCopiesAndSkipsMissingTargets(t *testing.T) {
	// SyncToHarnessDirs 的输入就是 Materialize 的输出目录。
	src, err := Materialize(t.TempDir(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	targets := []string{
		filepath.Join(t.TempDir(), "claude"),
		filepath.Join(t.TempDir(), "codex", "nested"),
	}
	written, err := SyncToHarnessDirs(src, targets)
	if err != nil {
		t.Fatalf("SyncToHarnessDirs: %v", err)
	}
	if len(written) != 2 {
		t.Fatalf("written = %v, want 2 targets", written)
	}
	for _, target := range targets {
		for _, meta := range List() {
			path := filepath.Join(target, meta.Name+".md")
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			want, _ := Get(meta.Name)
			if string(got) != want {
				t.Fatalf("synced %s differs", path)
			}
		}
	}
	// 不存在的目标：SyncToHarnessDirs 按「发现目录」语义可以创建它，
	// 因此不报错、正常写入；写失败的目标才跳过。这里用不可写父目录验证跳过。
	roParent := filepath.Join(t.TempDir(), "ro")
	if err := os.MkdirAll(roParent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roParent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roParent, 0o755) })
	written, err = SyncToHarnessDirs(src, []string{filepath.Join(roParent, "sub")})
	if err != nil {
		t.Fatalf("SyncToHarnessDirs unwritable: %v", err)
	}
	if len(written) != 0 {
		t.Fatalf("unwritable target reported written=%v", written)
	}
}
