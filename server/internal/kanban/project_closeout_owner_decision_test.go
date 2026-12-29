package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func ownerFixture(t *testing.T, reason string) *lcCloseoutFixture {
	t.Helper()
	f := newLCCloseout(t)
	dir := f.store.root.RootPath
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: dir, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	tieredGitDocs(t, dir)
	tieredGitCommit(t, dir, "main.go", "package labels\nfunc Label() string { return \"blue\" }\n")
	tieredGitCommit(t, dir, "report.md", "go test ./labels -run TestLabel\nPASS TestLabel (blue)\n")
	id := f.tasks["task-a"]
	request := "将 Label 的返回值设为 blue，并提交验证报告"
	status := "failed"
	if reason == "" {
		status = "passed"
		request = "将 Label 的返回值设为 red，并提交验证报告"
	}
	tieredOriginEvent(t, f.store, id, "owner-origin", request)
	ctx := t.Context()
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, id)
	must(t, err, "run")
	baseline, err := projectReviewBaseline(ctx, dir, task, run, projectCloseoutArgs{DeliveryFiles: []string{"main.go", "report.md"}})
	must(t, err, "baseline")
	baseline.Inputs, err = projectReviewInputs(ctx, f.store, task, run)
	must(t, err, "inputs")
	raw, _ := json.Marshal(baseline)
	tieredReviewRow(t, f, "review-a", id, f.runID, status, run.Revision, "[]", reason)
	_, err = f.store.db.Exec("UPDATE project_delivery_reviews SET graph_hash=?, baseline_json=? WHERE action_id='review-a'", run.GraphHash, string(raw))
	must(t, err, "bind review")
	return f
}

func ownerInspect(t *testing.T, f *lcCloseoutFixture) map[string]any {
	t.Helper()
	var result map[string]any
	f.seq++
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			raw, _ := json.Marshal(map[string]any{"view": "owner_evidence", "task": f.tasks["task-a"], "run_id": f.runID})
			reply, err := tool.Handler(ctx, raw)
			if err != nil {
				return err
			}
			return json.Unmarshal([]byte(reply), &result)
		}
		return fmt.Errorf("missing project_inspect")
	}
	f.postAndServe(t, fmt.Sprintf("inspect-%d", f.seq), "核读原始要求、差异及验证")
	if result["snapshot"] == nil {
		t.Fatalf("owner evidence unavailable: %v", result)
	}
	return result
}

func TestProjectOwnerDecisionReproduction(t *testing.T) {
	for _, reason := range []string{"context deadline exceeded", "project review: expected one JSON object", ""} {
		t.Run(reason, func(t *testing.T) {
			f := ownerFixture(t, reason)
			id := f.tasks["task-a"]
			a := tieredArgs(id, f.runID, AcceptanceItemInput{Text: "Label", EvidenceClass: AcceptanceArtifact, EvidenceRef: "main.go"}, AcceptanceItemInput{Text: "验证", EvidenceClass: AcceptanceArtifact, EvidenceRef: "report.md"})
			_, _, _, err := checkProjectCloseout(t.Context(), f.svc, f.store, f.rootID, "record_acceptance", a)
			if reason != "" && (err == nil || !strings.Contains(err.Error(), "independent review required")) {
				t.Fatalf("expected strict review gate: %v", err)
			}
			if reason == "" && err != nil {
				t.Fatalf("machine gate: %v", err)
			}
			t.Logf("machine registration gate: %v", err)
			view := ownerInspect(t, f)
			body := fmt.Sprint(view["content"])
			for _, want := range []string{"Label", "blue", "PASS TestLabel", "main.go", "report.md"} {
				if !strings.Contains(body, want) {
					t.Fatalf("missing %s: %s", want, body)
				}
			}
			if reason == "" && !strings.Contains(body, "red") {
				t.Fatal("missing actual requirement")
			}
		})
	}
}

func ownerFields(t *testing.T, f *lcCloseoutFixture, outcome string) map[string]any {
	t.Helper()
	notes := map[string]string{"requirements": "核对 Label 原始要求", "diff": "检查 main.go 和报告", "verification": "报告中的 TestLabel 与当前提交对应", "risk": "仅修改标签文本", "independent_review": "原要求未指定独立模型", "approvals": "只登记当前产物"}
	checks := map[string]ownerCheck{}
	for k, v := range notes {
		checks[k] = ownerCheck{"verified", v}
	}
	d := &ownerDecision{Outcome: outcome, Snapshot: ownerInspect(t, f)["snapshot"].(string), Basis: "逐行比对 main.go 与原要求", Disagreement: "复核工具中断，已核读测试报告", Checks: checks}
	items := []AcceptanceItemInput{}
	switch outcome {
	case "complete":
		d.Command = "go test ./labels -run TestLabel"
		d.Report, d.Result = "report.md", "PASS TestLabel (blue)"
		items = []AcceptanceItemInput{{Text: "Label", EvidenceClass: AcceptanceArtifact, EvidenceRef: "main.go"}, {Text: "报告", EvidenceClass: AcceptanceArtifact, EvidenceRef: d.Report}}
	case "repair":
		checks["requirements"] = ownerCheck{"defect", "颜色不符"}
		d.Disagreement = "机器通过但返回 blue，原要求为 red"
	case "supplement":
		checks["verification"] = ownerCheck{"open", "缺少验证"}
		d.Basis = "缺少对照测试记录"
	case "block":
		checks["risk"] = ownerCheck{"open", "等待确认"}
		d.Basis = "待确认标签规范"
	}
	return map[string]any{"items": items, "owner_decision": d}
}

func TestProjectOwnerDecisionOutcomes(t *testing.T) {
	for _, tc := range []struct{ choice, reason, state string }{
		{"complete", "", "ready"},
		{"supplement", "review lacks file evidence", "owner_supplement"},
		{"repair", "", "owner_repair"},
		{"block", "context deadline exceeded", "owner_block"},
	} {
		t.Run(tc.choice, func(t *testing.T) {
			f := ownerFixture(t, tc.reason)
			id := f.tasks["task-a"]
			ctx := t.Context()
			if tc.choice == "repair" {
				a := ownerFields(t, f, "complete")
				delete(a, "owner_decision")
				f.approve(t, f.request(t, "record_acceptance", a, true))
				if rec := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id); rec.State != "ready" {
					t.Fatalf("expected misleading machine pass: %+v", rec)
				}
			}
			fields := ownerFields(t, f, tc.choice)
			ask := f.request(t, "record_acceptance", fields, true)
			if rec := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id); rec.State != "approval_pending" {
				t.Fatalf("approval skipped %+v", rec)
			}
			f.approve(t, ask)
			rec := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id)
			if rec == nil || rec.State != tc.state || rec.ActionID != ask.ActionPayload["action_id"] {
				t.Fatalf("workbench: %+v", rec)
			}
			if tc.choice != "complete" {
				f.request(t, "complete_task", map[string]any{"summary": "ignored hold"}, false)
				f.request(t, "record_acceptance", lcEvidence("main.go"), false)
				if tc.choice == "repair" {
					saved, err := f.store.ListAcceptanceItems(ctx, id, f.runID)
					if err != nil || len(saved) != 2 {
						t.Fatalf("lost evidence: %v %v", saved, err)
					}
				}
				return
			}
			f.approve(t, f.request(t, "complete_task", map[string]any{"summary": "已核读原要求和报告"}, true))
			task, err := f.store.GetTask(ctx, id)
			if err != nil || task.Status != StatusSuccess {
				t.Fatalf("completion: %s %v", task.Status, err)
			}
			r, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
			if err != nil || r.Status != "passed" {
				t.Fatalf("changed machine verdict: %+v %v", r, err)
			}
		})
	}
}

func TestProjectOwnerDecisionGuards(t *testing.T) {
	for _, mode := range []string{"risk", "explicit_cn", "explicit_en", "unknown", "missing", "findings", "missing_check", "unresolved", "wrong_report", "no_code", "cross_run", "stale_snapshot", "incomplete_review"} {
		t.Run(mode, func(t *testing.T) {
			reason := "context deadline exceeded"
			switch mode {
			case "missing_check", "unresolved", "wrong_report", "no_code", "cross_run", "stale_snapshot":
				reason = ""
			}
			f := ownerFixture(t, reason)
			id := f.tasks["task-a"]
			switch mode {
			case "risk":
				tieredReviewDemand(t, f, "部署到生产环境")
			case "explicit_cn":
				tieredReviewDemand(t, f, "本次交付必须经过独立复核")
			case "explicit_en":
				tieredReviewDemand(t, f, "Please review the document before closing")
			case "unknown", "missing", "findings", "incomplete_review":
				detail := map[string]string{"missing": "review lacks file evidence", "unknown": "unclassified failure", "findings": "context deadline exceeded", "incomplete_review": "review did not complete"}[mode]
				findings := "[]"
				if mode == "findings" {
					findings = `["returns the wrong label"]`
				}
				_, err := f.store.db.Exec("UPDATE project_delivery_reviews SET error=?,findings_json=?", detail, findings)
				must(t, err, "failure")
			}
			fields := ownerFields(t, f, "complete")
			d := fields["owner_decision"].(*ownerDecision)
			switch mode {
			case "missing_check":
				delete(d.Checks, "approvals")
			case "unresolved":
				d.Checks["risk"] = ownerCheck{"open", "unknown"}
			case "wrong_report":
				d.Result = "PASS made-up test"
			case "no_code":
				fields["items"] = fields["items"].([]AcceptanceItemInput)[1:]
			case "cross_run":
				fields["run_id"] = "run-other"
			case "stale_snapshot":
				tieredReviewDemand(t, f, "改为 green")
			}
			f.request(t, "record_acceptance", fields, false)
			if r, err := lastOwnerReceipt(t.Context(), f.store, id, f.runID); err != nil || r.decision != nil {
				t.Fatalf("unexpected receipt: %+v %v", r, err)
			}
		})
	}
}

func TestProjectOwnerDecisionRecheck(t *testing.T) {
	for _, mode := range []string{"revoked", "read_revoked", "revision", "run", "git", "original", "approval_actor", "evidence", "prior_decision", "late_review"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := ownerFixture(t, "")
			id := f.tasks["task-a"]
			fields := ownerFields(t, f, "complete")
			ask := f.request(t, "record_acceptance", fields, true)
			switch mode {
			case "read_revoked":
				f.svc.SetProjectDialogReadGrant(nil)
			case "revoked":
				must(t, f.svc.SetProjectDialogActionPilot(nil), "revoke")
			case "revision":
				_, err := f.store.db.Exec("UPDATE runflows SET revision=revision+1 WHERE id=?", f.runID)
				must(t, err, "revision")
			case "run":
				must(t, f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "other", TaskID: id, Revision: 1, Graph: wfDef(wfNode("other", NodeKindAgent))}), "run")
			case "git":
				tieredGitCommit(t, f.store.root.RootPath, "main.go", "package other\n")
			case "original":
				tieredReviewDemand(t, f, "改为 red")
			case "evidence":
				_, err := f.store.db.Exec(`UPDATE runflow_nodes SET output_json='{"outcome":"new"}' WHERE run_id=?`, f.runID)
				must(t, err, "output")
			case "prior_decision":
				f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "block"), true))
			case "late_review":
				tieredReviewRow(t, f, "late", id, f.runID, "passed", 1, "[]", "")
			}
			ask = claimResume(t, f.life, ask)
			if mode == "approval_actor" {
				ask.UserID = "wrong-actor"
			}
			if _, err := f.svc.ResumeApprovedProjectAction(ctx, ask); err == nil {
				t.Fatal("obsolete approval applied")
			}
			saved, err := f.store.ListAcceptanceItems(ctx, id, f.runID)
			if err != nil || len(saved) > 0 {
				t.Fatalf("unexpected registration: %v %v", saved, err)
			}
		})
	}
}

func TestProjectOwnerDecisionConcurrentLateReceipt(t *testing.T) {
	for _, choice := range []string{"complete", "repair"} {
		t.Run(choice, func(t *testing.T) {
			f := ownerFixture(t, "")
			id := f.tasks["task-a"]
			ctx := t.Context()
			f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, choice), true))
			prior, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
			must(t, err, "prior")
			done := make(chan error, 1)
			go func() {
				_, err := f.store.db.Exec(`INSERT INTO project_delivery_reviews SELECT 'late-pass',task_id,run_id,'passed',selection_json,baseline_json,run_revision,graph_hash,'[]','',notified,updated_at FROM project_delivery_reviews WHERE action_id='review-a'`)
				done <- err
			}()
			_ = f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id)
			must(t, <-done, "late pass")
			got := f.svc.TaskAcceptanceRecovery(ctx, f.rootID, id)
			if got == nil || got.ready() || got.ActionID != prior.action || choice == "complete" && got.State != "review_stale" || choice == "repair" && got.State != "owner_repair" {
				t.Fatalf("overwritten: %+v", got)
			}
			list := f.store.ProjectReviewSummaries(ctx, []string{id})[id]
			if list == nil || list.State != "owner_"+choice || list.RunID != f.runID {
				t.Fatalf("list: %+v", list)
			}
			f.request(t, "complete_task", map[string]any{"summary": "late pass"}, false)
		})
	}
}

func TestProjectOwnerDecisionEvidencePages(t *testing.T) {
	f := ownerFixture(t, "context deadline exceeded")
	tieredGitCommit(t, f.store.root.RootPath, "helper.go", "package labels\n//"+strings.Repeat("逐页核实", 2000)+"\n")
	var pages ownerEvidencePages
	read := func(offset int) (map[string]any, error) {
		b, err := pages.inspect(t.Context(), f.svc, f.store, f.tasks["task-a"], f.runID, offset, 0)
		if err != nil {
			return nil, err
		}
		var out map[string]any
		err = json.Unmarshal([]byte(b), &out)
		return out, err
	}
	if _, err := read(12000); err == nil {
		t.Fatal("skipped first page")
	}
	first, err := read(0)
	must(t, err, "first page")
	if first["snapshot"] != nil || first["next_offset"] == nil {
		t.Fatalf("incomplete evidence received snapshot")
	}
	next := int(first["next_offset"].(float64))
	f.switchTaskToProject(t, "task-b")
	f.registerPilot(t, "task-b", 2)
	otherID := f.tasks["task-b"]
	run := &Runflow{ID: "run-second", TaskID: otherID, Revision: 1, Graph: wfDef(wfNode("build", NodeKindAgent))}
	must(t, f.store.CreateRunflowAndSetEngine(t.Context(), run), "second Run")
	must(t, f.store.UpsertRunflowNode(t.Context(), RunflowNode{ID: "other-build", RunID: run.ID, NodeID: "build", Status: RunflowNodeSuccess, Output: map[string]any{"outcome": "done"}}), "second receipt")
	tieredOriginEvent(t, f.store, otherID, "second-origin", "核对第二张卡")
	if _, err := pages.inspect(t.Context(), f.svc, f.store, otherID, run.ID, 0, 8000); err != nil {
		t.Fatal(err)
	}
	f.registerPilot(t, "task-a", 2)
	if _, err := read(next); err != nil {
		t.Fatalf("interleaved cards lost cursor: %v", err)
	}
	first, err = read(0)
	must(t, err, "reset first")
	next = int(first["next_offset"].(float64))
	tieredReviewDemand(t, f, "new requirement")
	if _, err := read(next); err == nil {
		t.Fatal("mixed versions")
	}
	offset := 0
	var full string
	for {
		page, err := read(offset)
		must(t, err, "page")
		full += page["content"].(string)
		if page["snapshot"] != nil {
			break
		}
		offset = int(page["next_offset"].(float64))
	}
	if !strings.Contains(full, strings.Repeat("逐页核实", 2000)) || !strings.Contains(full, "new requirement") {
		t.Fatal("incomplete diff")
	}
	large, err := pages.inspect(t.Context(), f.svc, f.store, f.tasks["task-a"], f.runID, 0, 48000)
	must(t, err, "large page")
	var largePage map[string]any
	if err = json.Unmarshal([]byte(large), &largePage); err != nil || largePage["snapshot"] == nil || largePage["next_offset"] != nil {
		t.Fatalf("bounded large page did not finish snapshot: %v %s", err, large)
	}
	start := strings.Index(full, "逐页核实")
	if _, err := pages.inspect(t.Context(), f.svc, f.store, f.tasks["task-a"], f.runID, 0, start); err != nil {
		t.Fatal(err)
	}
	if _, err := pages.inspect(t.Context(), f.svc, f.store, f.tasks["task-a"], f.runID, start, 1); err == nil || !strings.Contains(err.Error(), "INVALID_PAGE_SIZE") {
		t.Fatalf("non-advancing UTF-8 page: %v", err)
	}
}

func TestProjectOwnerDecisionClassifiesEvidence(t *testing.T) {
	for reason, state := range map[string]string{"review lacks file evidence": "evidence_missing", "review did not pass": "review_not_passed", "context deadline exceeded": "review_timeout", "project review: expected one JSON object": "review_invalid_output"} {
		f := ownerFixture(t, reason)
		id := f.tasks["task-a"]
		got := f.svc.TaskAcceptanceRecovery(t.Context(), f.rootID, id)
		list := f.store.ProjectReviewSummaries(t.Context(), []string{id})[id]
		if got == nil || got.State != state || list == nil || list.State != state {
			t.Errorf("%s: list=%+v detail=%+v", reason, list, got)
		}
	}
}

func TestProjectOwnerDecisionAfterRegistration(t *testing.T) {
	for _, what := range []string{"commit", "items", "review", "revoked"} {
		t.Run(what, func(t *testing.T) {
			f := ownerFixture(t, "")
			ctx := t.Context()
			id := f.tasks["task-a"]
			f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "complete"), true))
			ask := claimResume(t, f.life, f.request(t, "complete_task", map[string]any{"summary": "Label blue"}, true))
			switch what {
			case "commit":
				tieredGitCommit(t, f.store.root.RootPath, "main.go", "package labels\n")
			case "items":
				_, err := f.store.ReplaceAcceptanceItems(ctx, id, f.runID, []AcceptanceItemInput{tieredDocItem()})
				must(t, err, "replace")
			case "review":
				tieredReviewRow(t, f, "late-fail", id, f.runID, "failed", 1, `["wrong label"]`, "review did not pass")
			case "revoked":
				f.svc.SetProjectDialogReadGrant(nil)
			}
			if _, err := f.svc.ResumeApprovedProjectAction(ctx, ask); err == nil {
				t.Fatal("obsolete completion applied")
			}
			task, err := f.store.GetTask(ctx, id)
			if err != nil || task.Status == StatusSuccess {
				t.Fatalf("completed %v %v", task.Status, err)
			}
		})
	}
}

func TestProjectOwnerDecisionMergedNode(t *testing.T) {
	for _, supplement := range []bool{false, true} {
		t.Run(fmt.Sprintf("supplement=%t", supplement), func(t *testing.T) {
			f := ownerMergedFixture(t, supplement)
			if supplement {
				f.request(t, "complete_task", map[string]any{"summary": "late verdict alone"}, false)
				if rec := f.svc.TaskAcceptanceRecovery(t.Context(), f.rootID, f.tasks["task-a"]); rec == nil || rec.State != "owner_supplement" {
					t.Fatalf("late pass displaced supplement: %+v", rec)
				}
			}
			fields := ownerFields(t, f, "complete")
			if !supplement {
				delete(fields, "owner_decision")
			} else {
				d := fields["owner_decision"].(*ownerDecision)
				d.Disagreement = "原复核超时，补交 TestContrast 后当前版本独立复核通过"
				d.Basis = "重新核对 main.go、完整差异和新增的 TestContrast 记录"
				d.Result = "PASS TestContrast"
			}
			f.approve(t, f.request(t, "record_acceptance", fields, true))
			f.approve(t, f.request(t, "complete_task", map[string]any{"summary": "Label blue, TestContrast verified"}, true))
			history, err := ownerReviewHistory(t.Context(), f.store, f.tasks["task-a"], f.runID)
			if err != nil || len(history) != 2 || history[0].Status != "failed" || history[0].Error != "context deadline exceeded" || history[1].Status != "passed" {
				t.Fatalf("review history: %+v %v", history, err)
			}
			got, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
			if err != nil || got.Status != StatusSuccess {
				t.Fatalf("completion: %s %v", got.Status, err)
			}
		})
	}
}

func TestProjectOwnerDecisionMergedNodeGuards(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"active", "UPDATE task_worktrees SET state='active'"},
		{"not_closed", "UPDATE task_worktrees SET state='merged'"},
		{"wrong_node", "UPDATE task_worktrees SET node_run_id='another-node'"},
		{"wrong_branch", "UPDATE task_worktrees SET branch='another-source'"},
		{"wrong_path", "UPDATE task_worktrees SET path=path||'-other'"},
		{"unknown", "UPDATE task_worktrees SET merged_commit=''"},
		{"wrong_target", "UPDATE runflows SET integration_branch='node-label'"},
		{"incomplete_reads", `UPDATE project_review_artifacts SET paths_json='["main.go","report.md"]'`},
		{"stale_commit", `UPDATE project_delivery_reviews SET baseline_json=json_set(baseline_json,'$.commit','stale') WHERE status='passed'`},
		{"not_integrated", ""},
		{"changed_after_approval", "UPDATE task_worktrees SET state='active'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ownerMergedFixture(t, true)
			ctx, id := t.Context(), f.tasks["task-a"]
			var approved PendingAsk
			if tc.name == "changed_after_approval" {
				approved = claimResume(t, f.life, f.request(t, "record_acceptance", ownerFields(t, f, "complete"), true))
			}
			if tc.name == "not_integrated" {
				// Advance only the node branch. The registry and node still agree on the old merge.
				dir := f.store.root.RootPath
				for _, args := range [][]string{{"checkout", "node-label"}, {"commit", "--allow-empty", "-m", "unmerged work"}, {"checkout", "task-delivery"}} {
					_, err := projectBaselineGit(ctx, dir, args...)
					must(t, err, "advance source")
				}
			} else {
				result, err := f.store.db.ExecContext(ctx, tc.change)
				must(t, err, "alter fixture evidence")
				if n, _ := result.RowsAffected(); n != 1 {
					t.Fatalf("changed %d rows", n)
				}
			}
			if approved.ID != "" {
				if _, err := f.svc.ResumeApprovedProjectAction(ctx, approved); err == nil {
					t.Fatal("obsolete approval applied")
				}
			} else {
				view := ownerInspect(t, f)
				if !strings.Contains(fmt.Sprint(view["policy_questions"]), "separate_node_workspace") {
					t.Fatalf("lost workspace guard: %v", view["policy_questions"])
				}
				f.request(t, "record_acceptance", ownerFields(t, f, "complete"), false)
			}
			prior, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
			if err != nil || prior.decision == nil || prior.decision.Outcome != "supplement" {
				t.Fatalf("supplement displaced: %+v %v", prior, err)
			}
		})
	}
}

func TestProjectOwnerEvidenceSplitGoalAndSnapshot(t *testing.T) {
	f := ownerFixture(t, "review lacks file evidence")
	ctx := t.Context()
	_, err := f.store.db.ExecContext(ctx, `UPDATE task_events SET payload_json=json_set(payload_json,'$.project_split',json('{"message_id":"m","sequence":1,"goal":"只同步三份文档"}')) WHERE id='owner-origin'`)
	must(t, err, "split")
	before := ownerInspect(t, f)
	if body := fmt.Sprint(before["content"]); !strings.Contains(body, "只同步三份文档") || !strings.Contains(body, "将 Label 的返回值设为 blue") {
		t.Fatalf("missing scoped goal or original request: %s", body)
	}
	_, err = f.store.db.ExecContext(ctx, `UPDATE task_events SET payload_json=json_set(payload_json,'$.project_split.goal','只做外部取证') WHERE id='owner-origin'`)
	must(t, err, "change goal")
	after := ownerInspect(t, f)
	if before["snapshot"] == after["snapshot"] {
		t.Fatal("snapshot ignored changed goal")
	}
}
