package kanban

import (
	"strings"
	"testing"
)

func TestProjectRouterPromptContract(t *testing.T) {
	prompt := projectRouterPrompt
	if prompt == "" {
		t.Fatal("project router prompt is empty")
	}
	for _, want := range []string{
		"project_tasks(progress=true)",
		"可立即推进的原卡", "project_schedule_check", "不得把查询、承诺或后台活动当成进展",
		`project_tasks(task="#319")`,
		"验收、返修和下一步",
		"router_start_runflow",
		"动作序号由工具自动分配",
		"project_request_repair",
		"收尾操作可省略当前任务的 run_id",
		"仅有一个可返修节点或系统已给出有效 repair_source，可省略对应参数",
		"project_record_acceptance",
		"project_complete_task",
		"project_archive_task", "force_close", "未验证项", "project_manage", "不为收尾另建任务",
		"proposal_queued", "已交接，待后续回合", "not_bound_this_turn", "仅限本轮",
		"必须传已核实的 run_id 和 revision",
		"普通交付可由负责人按原要求和当前证据核验、自行验收",
		"高风险、范围不明、非文件成果或用户明确要求独立复核时",
		"必须取得有效独立复核",
		"审批、身份与产品方向问题交用户决定，不代批",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("project router prompt is missing contract %q", want)
		}
	}
	for _, obsolete := range []string{
		"代码交付默认走独立复核",
		"常规文档须核实原始要求",
		"再比较模型请求数、工具调用数和 token",
	} {
		if strings.Contains(prompt, obsolete) {
			t.Errorf("project router prompt retains obsolete guidance %q", obsolete)
		}
	}
	if got := len(prompt); got > 9000 {
		t.Errorf("project router prompt is %d bytes; want at most 9000", got)
	}
}
