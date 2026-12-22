package scheduled

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scheduledSourceFiles 是本包的源码文件集合。执行入口落在哪一个是拆分细节，
// 守卫必须跟着它走而不是钉死一个文件名。
func scheduledSourceFiles(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	out := map[string]string{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("读 %s 失败: %v", p, err)
		}
		out[p] = string(b)
	}
	return out
}

// 定时任务改跑已保存 Workflow 后，服务端发起的回合只剩 workflow 执行器这一条：
// AppContext.executeWorkflowTurn 置 pending 并带 mindfs_id 收尾，守卫在
// api/workflow_turn_identity_guard_test.go。调度层自己不得再有一份回合驱动代码 ——
// 旧定时任务的 BroadcastSession*/EndSessionTurn 轨迹已被 Workflow Run 的
// Run/RunflowNode 事件取代，留着会形成既不执行也不更新的死分支。
func TestScheduledPathHasNoLegacyTurnDriver(t *testing.T) {
	forbidden := []string{
		"SessionActivityBroadcaster", "BroadcastSession", "EndSessionTurn",
		"SetSessionPendingReply", "NewMindFSID(", "usecase.SendMessage(",
		"BroadcastScheduledTask",
	}
	var joined strings.Builder
	for path, src := range scheduledSourceFiles(t) {
		code := stripLineComments(src)
		joined.WriteString(code)
		for _, token := range forbidden {
			if strings.Contains(code, token) {
				t.Fatalf("%s 仍含旧定时回合/广播入口 %q；新轨迹走 Workflow Run，不要留兼容分支", path, token)
			}
		}
	}
	if !strings.Contains(joined.String(), "RunSavedWorkflow(") {
		t.Fatal("调度层没有把执行委托给已保存 Workflow 的 RunSavedWorkflow 入口")
	}
}

// stripLineComments 去掉行注释，保留行号（注释行置空），供源码扫描忽略解释性文字。
func stripLineComments(src string) string {
	lines := strings.Split(src, "\n")
	for i, line := range lines {
		if idx := strings.Index(line, "//"); idx >= 0 {
			lines[i] = line[:idx]
		}
	}
	return strings.Join(lines, "\n")
}
