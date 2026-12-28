package kanban

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #308 分级收尾：常规文档交付允许负责人核实可追溯证据后完成，不强制另调
// 复核模型；高风险、明确要求独立复核等保持严格。全部场景只用夹具数据。

// newTieredCloseout 在项目根建带真实基线的 Git 工作区：默认分支上是基线提交，
// 交付分支上提交文档产物；卡片原文（task_created）不含独立复核要求。
func newTieredCloseout(t *testing.T) *lcCloseoutFixture {
	t.Helper()
	f := newLCCloseout(t)
	tieredGitDocs(t, f.store.root.RootPath)
	tieredOriginEvent(t, f.store, f.tasks["task-a"], "evt-tier-origin", "整理并交付文档说明")
	return f
}

// tieredGitDocs 造「基线在默认分支、交付在分支上的真实拓扑」：基线不可确认
// 时收尾必须不降级，所以夹具必须给出可推导的分叉点。
func tieredGitDocs(t *testing.T, dir string) {
	t.Helper()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init")
	git("config", "user.name", "tiered-test")
	git("config", "user.email", "tiered@example.invalid")
	// 基线提交只含放行清单；交付分支上的文档与非文档产物都能入库。
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/*\n!/.gitignore\n!/notes.md\n!/report.md\n!/main.go\n!/deploy.sh\n!/helper.go\n"), 0600), "ignore")
	git("add", ".gitignore")
	git("commit", "-m", "baseline")
	git("checkout", "-b", "task-delivery")
	must(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte("# 交付说明\n"), 0600), "notes")
	must(t, os.WriteFile(filepath.Join(dir, "report.md"), []byte("# 验证报告\n"), 0600), "report")
	git("add", "notes.md", "report.md")
	git("commit", "-m", "docs delivery")
}

// tieredGitCommit 在交付分支上追加一个提交（测试变更范围用）。
func tieredGitCommit(t *testing.T, dir, name, content string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0600), "write artifact")
	c := exec.Command("git", "-C", dir, "add", name)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git add %s: %v %s", name, err, out)
	}
	c = exec.Command("git", "-C", dir, "commit", "-m", "delivery: "+name)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git commit %s: %v %s", name, err, out)
	}
}

// tieredOriginEvent 写入卡片原文事件；空 input 模拟原文缺失或解析失败的场景由调用方控制。
func tieredOriginEvent(t *testing.T, store *TaskStore, taskID, eventID, input string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"input": input})
	_, err := store.db.ExecContext(context.Background(),
		`INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES(?,?,'task_created',?,?)`,
		eventID, taskID, string(payload), time.Now().UTC().Format(time.RFC3339Nano))
	must(t, err, "insert origin event")
}

func tieredReviewDemand(t *testing.T, f *lcCloseoutFixture, input string) {
	t.Helper()
	tieredOriginEvent(t, f.store, f.tasks["task-a"], "evt-tier-demand", input)
}

func tieredReviewRow(t *testing.T, f *lcCloseoutFixture, actionID, taskID, runID, status string, revision int, findings, reviewErr string) {
	t.Helper()
	ctx := context.Background()
	must(t, projectReviewSchema(ctx, f.store), "review schema")
	_, err := f.store.db.ExecContext(ctx,
		`INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,findings_json,error,updated_at)
		 VALUES(?,?,?,?,?,'{}',?,'',?,?,?)`,
		actionID, taskID, runID, status, `{"Agent":"codex","Model":"luna"}`, revision, findings, reviewErr, time.Now().UTC().Format(time.RFC3339Nano))
	must(t, err, "insert review row")
}

func tieredArgs(taskID, runID string, items ...AcceptanceItemInput) projectCloseoutArgs {
	seq := 0
	return projectCloseoutArgs{ActionSeq: &seq, TaskID: taskID, RunID: runID, Items: items}
}

func tieredDocItem() AcceptanceItemInput {
	return AcceptanceItemInput{Text: "文档交付", EvidenceClass: AcceptanceArtifact, EvidenceRef: "notes.md"}
}

// 核心反例：普通文档交付、当前版本、完整可核验证据与负责人核实依据，修复前
// 因缺独立模型 passed 被拒；修复后经负责人审批完成，全程不调用复核模型。
func TestProjectCloseoutTieredRoutineDocsClose(t *testing.T) {
	f := newTieredCloseout(t)
	ctx := context.Background()
	a := f.request(t, "record_acceptance", lcEvidence("notes.md"), true)
	if items, err := f.store.ListAcceptanceItems(ctx, a.TaskID, "run-closeout"); err != nil || len(items) != 0 {
		t.Fatalf("wrote before approval: %v %v", items, err)
	}
	f.approve(t, a)
	b := f.request(t, "complete_task", map[string]any{"summary": "负责人核实文档交付与已提交证据一致"}, true)
	f.approve(t, b)
	task, err := f.store.GetTask(ctx, b.TaskID)
	if err != nil || !isTerminalStatus(task.Status) {
		t.Fatalf("routine docs delivery not completed: %+v %v", task, err)
	}
	var reviews int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_delivery_reviews`).Scan(&reviews); err != nil || reviews != 0 {
		t.Fatalf("review model invoked for routine delivery: %d %v", reviews, err)
	}
}

// 严格分支保持严格：非文档产物、非文件成果、卡片明确要求独立复核都仍须
// review passed，且调用者无法通过参数自报降级。
func TestProjectCloseoutTieredStrictDeliveryStaysStrict(t *testing.T) {
	for _, mode := range []string{"code_artifact", "nonfile_evidence", "explicit_review_demand", "mixed_delivery"} {
		t.Run(mode, func(t *testing.T) {
			f := newTieredCloseout(t)
			ctx := context.Background()
			var args projectCloseoutArgs
			switch mode {
			case "code_artifact":
				args = tieredArgs(f.tasks["task-a"], "run-closeout", AcceptanceItemInput{Text: "代码", EvidenceClass: AcceptanceArtifact, EvidenceRef: "main.go"})
			case "nonfile_evidence":
				args = tieredArgs(f.tasks["task-a"], "run-closeout", AcceptanceItemInput{Text: "回复", EvidenceClass: AcceptanceIndependentVerification, EvidenceRef: "nonfile:1"})
			case "explicit_review_demand":
				tieredReviewDemand(t, f, "完成后必须由独立复核确认交付")
				args = tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())
			case "mixed_delivery":
				args = tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem(), AcceptanceItemInput{Text: "脚本", EvidenceClass: AcceptanceArtifact, EvidenceRef: "deploy.sh"})
			}
			_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
			if err == nil || !strings.Contains(err.Error(), "independent review required") {
				t.Fatalf("strict delivery bypassed the review gate: %v", err)
			}
		})
	}
}

// 分级是服务端判定：调用者自报 tier / review_required 一律按未知字段拒绝。
func TestProjectCloseoutTieredNoCallerDeclaredTier(t *testing.T) {
	f := newTieredCloseout(t)
	f.request(t, "complete_task", map[string]any{"summary": "x", "tier": "routine"}, false)
	f.request(t, "complete_task", map[string]any{"summary": "x", "review_required": false}, false)
	f.request(t, "record_acceptance", map[string]any{
		"items": []any{map[string]any{"text": "文档交付", "evidence_class": "artifact", "evidence_ref": "notes.md"}},
		"tier":  "routine",
	}, false)
}

// 复核状态与分级交互：running 等原事件；failed 不自动判缺陷也不自动通过，
// 常规交付由负责人凭绑定当前提交的证据补证核实；严格交付仍被 failed 阻断；
// passed 的版本失配（Run 变化）必须阻断，保留原始复核结果。
func TestProjectCloseoutTieredReviewStates(t *testing.T) {
	t.Run("running_review_waits", func(t *testing.T) {
		f := newTieredCloseout(t)
		tieredReviewRow(t, f, "review-running", f.tasks["task-a"], "run-closeout", "running", 1, "[]", "")
		ctx := context.Background()
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem()))
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("running review must wait for the original event: %v", err)
		}
	})
	t.Run("failed_review_tool_limit_supplemented", func(t *testing.T) {
		// #302/#307 场景：只读复核不能重跑测试、正文不能证明 Git 身份。
		// 工具限制不是缺陷也不是通过：负责人凭绑定当前提交的报告补证核实。
		f := newTieredCloseout(t)
		ctx := context.Background()
		tieredReviewRow(t, f, "review-limited", f.tasks["task-a"], "run-closeout", "failed", 1, "[]", "review lacks file evidence")
		a := f.request(t, "record_acceptance", lcEvidence("report.md"), true)
		f.approve(t, a)
		b := f.request(t, "complete_task", map[string]any{"summary": "负责人核实报告绑定当前提交且证据有效"}, true)
		f.approve(t, b)
		task, err := f.store.GetTask(ctx, b.TaskID)
		if err != nil || !isTerminalStatus(task.Status) {
			t.Fatalf("supplemented owner-verified closeout rejected: %+v %v", task, err)
		}
	})
	t.Run("failed_review_strict_blocks", func(t *testing.T) {
		f := newTieredCloseout(t)
		tieredReviewRow(t, f, "review-failed", f.tasks["task-a"], "run-closeout", "failed", 1, "[]", "")
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", AcceptanceItemInput{Text: "代码", EvidenceClass: AcceptanceArtifact, EvidenceRef: "main.go"})
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("failed review must not pass a strict delivery: %v", err)
		}
	})
	t.Run("passed_review_version_change_blocks", func(t *testing.T) {
		f := newTieredCloseout(t)
		tieredReviewRow(t, f, "review-stale", f.tasks["task-a"], "run-closeout", "passed", 99, "[]", "")
		ctx := context.Background()
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem()))
		if err == nil || !strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("stale passed review must block: %v", err)
		}
	})
}

// 缺证、未提交交付必须阻断，且不能借分级绕过证据有效性。
func TestProjectCloseoutTieredInvalidEvidenceBlocks(t *testing.T) {
	t.Run("missing_artifact", func(t *testing.T) {
		f := newTieredCloseout(t)
		ctx := context.Background()
		args := tieredArgs(f.tasks["task-a"], "run-closeout", AcceptanceItemInput{Text: "缺证", EvidenceClass: AcceptanceArtifact, EvidenceRef: "missing.md"})
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args)
		if err == nil || strings.Contains(err.Error(), "independent review required") {
			t.Fatalf("missing evidence must fail as an evidence gap: %v", err)
		}
	})
	t.Run("uncommitted_delivery", func(t *testing.T) {
		f := newTieredCloseout(t)
		must(t, os.WriteFile(filepath.Join(f.store.root.RootPath, "notes.md"), []byte("# 交付说明（未提交修改）\n"), 0600), "dirty file")
		ctx := context.Background()
		_, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem()))
		if err == nil || !strings.Contains(err.Error(), "not committed") {
			t.Fatalf("uncommitted delivery must block owner-verified closeout: %v", err)
		}
	})
}

// 跨卡与跨 Run 隔离：一张卡的复核在途不阻断另一张常规卡；代码卡仍须复核；
// 过期 run_id 一律拒绝。不按卡号特判。
func TestProjectCloseoutTieredCardAndRunIsolation(t *testing.T) {
	f := newTieredCloseout(t)
	ctx := context.Background()
	bID := f.tasks["task-b"]
	tieredOriginEvent(t, f.store, bID, "evt-tier-origin-b", "整理并交付文档说明")
	graph := wfDef(wfNode("build", NodeKindAgent))
	graph.Completion = nodeDoneContract()
	must(t, f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "run-b", TaskID: bID, Revision: 1, Graph: graph}), "run b")
	tieredReviewRow(t, f, "review-a-running", f.tasks["task-a"], "run-closeout", "running", 1, "[]", "")
	// 卡 a 的复核在途，卡 a 自己不能收尾。
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", tieredArgs(f.tasks["task-a"], "run-closeout", tieredDocItem())); err == nil {
		t.Fatal("card a proceeded during its running review")
	}
	// 卡 b 的常规文档交付不受卡 a 复核状态影响。
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", tieredArgs(bID, "run-b", tieredDocItem())); err != nil {
		t.Fatalf("card b blocked by card a's review state: %v", err)
	}
	// 卡 b 的代码交付仍须独立复核。
	code := tieredArgs(bID, "run-b", AcceptanceItemInput{Text: "代码", EvidenceClass: AcceptanceArtifact, EvidenceRef: "main.go"})
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", code); err == nil || !strings.Contains(err.Error(), "independent review required") {
		t.Fatalf("card b code delivery bypassed review: %v", err)
	}
	// 过期 Run 一律拒绝。
	stale := tieredArgs(bID, "run-old", tieredDocItem())
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", stale); err == nil {
		t.Fatal("stale run accepted")
	}
}

// completion_ready 展示与实际收尾门同一判定：常规文档交付登记后，review 视图
// 直接报 ready，不再要求先有 passed 复核。
func TestProjectCloseoutTieredCompletionReadyConsistent(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_tier_ready", nil)
	ctx := context.Background()
	tieredGitDocs(t, f.store.root.RootPath)
	taskID := "task-tier-ready"
	_, err := f.store.CreateTask(ctx, Task{ID: taskID, TaskNumber: 308, RootID: f.rootID, Status: StatusPending, Name: "文档交付"}, TaskEvent{ID: "evt-tier-ready", TaskID: taskID, Type: "tier_fixture", CreatedAt: time.Now()})
	must(t, err, "create task")
	tieredOriginEvent(t, f.store, taskID, "evt-tier-ready-origin", "整理并交付文档说明")
	graph := wfDef(wfNode("build", NodeKindAgent))
	graph.Completion = &CompletionContract{Requirements: []CompletionRequirement{{
		ID: "doc", Label: "文档交付", Kind: CompletionKindFileExists, Path: "notes.md",
	}}}
	run := &Runflow{ID: "run-tier", TaskID: taskID, Revision: 1, Graph: graph, NodeStates: map[string]string{"build": RunflowNodeSuccess}}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "run")
	root, err := f.svc.Roots.GetRoot(f.rootID)
	must(t, err, "root")
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(ctx context.Context, main ProjectContext, name, body string, check func() error) (string, error) {
		return "task_saved", nil
	}
	var ready *bool
	var gap string
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			out, err := tool.Handler(ctx, []byte(`{"view":"review","task":"` + taskID + `"}`))
			if err != nil {
				return RouterAgentResult{}, err
			}
			var parsed struct {
				CompletionReady *bool  `json:"completion_ready"`
				CompletionGap   string `json:"completion_gap"`
			}
			if err := json.Unmarshal([]byte(out), &parsed); err != nil {
				return RouterAgentResult{}, err
			}
			ready, gap = parsed.CompletionReady, parsed.CompletionGap
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	msg := f.postMessage(t, "tier-ready", "核对完成状态")
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	if ready == nil || !*ready {
		t.Fatalf("completion_ready disagrees with the tiered gate: ready=%v gap=%q", ready, gap)
	}
}