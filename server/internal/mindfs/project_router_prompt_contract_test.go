package mindfs

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"mindfs/internal/agentskills"
)

func TestProjectRouterPromptContract(t *testing.T) {
	prompt := projectRouterInstructions()
	if prompt == "" {
		t.Fatal("project router prompt is empty")
	}
	for _, want := range []string{
		"view=overview", "history", "launch=ordinary", "single_worker", "project_edit_document", "project_peer_edit_document", "allow_resource", "deny_resource", "revoke_resource", "wait_sources", "continuation_blockers", "turn_settled", "project_tasks(progress=true)", "router_validate_runflow", "project_session_review_status", "router_readonly_shell", "mixed_evidence", "proposal_receipt", "control.mode",
		"goal 写执行者的交付物和约束", "日常工作汇报从执行回执查看", "项目根省略 task_id", "首轮填全 delivery_files 和 dependency_files", "可立即推进的原卡", "project_schedule_check", "不得把查询、承诺或后台活动当成进展",
		`project_tasks(task="#319")`,
		"验收、返修和下一步",
		"router_start_runflow",
		"动作序号由工具自动分配",
		"project_request_repair",
		"收尾操作可省略当前任务的 run_id",
		"仅有一个可返修节点或系统已给出有效 repair_source，可省略对应参数",
		"project_record_acceptance",
		"project_complete_task", "独审通过也要核实用户指定的凭据",
		"project_archive_task", "force_close", "未验证项", "project_manage", "不为收尾另建任务",
		"proposal_queued", "可在主对话本轮启动",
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
		"事件只核实涉及任务", "project_control_run(answer", "代码交付默认走独立复核",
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

func TestProjectRouterSkillIdentity(t *testing.T) {
	raw, err := agentskills.Get("mindfs-project-router")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(raw, "\n---\n")
	got := projectRouterInstructions()
	if !ok || strings.TrimSpace(body) == "" || strings.Count(got, strings.TrimSpace(body)) != 1 || strings.Contains(got, "name: mindfs-") || strings.Contains(got, "{appName}") {
		t.Fatal("the runtime must include just the skill body once, with a rendered role")
	}
	hash := sha256.Sum256([]byte(got))
	cursor := &RouterSessionRecord{Status: RouterSessionActive, TurnID: "dialog:old", PromptHash: hex.EncodeToString(hash[:6])}
	if _, ok := projectDialogTurnMessageID(cursor); !ok {
		t.Fatal("matching instructions did not resume")
	}
	old := sha256.Sum256([]byte(strings.TrimSpace(projectRouterPrompt)))
	cursor.PromptHash = hex.EncodeToString(old[:6])
	if _, ok := projectDialogTurnMessageID(cursor); ok {
		t.Fatal("cursor without project skill reused")
	}
}
