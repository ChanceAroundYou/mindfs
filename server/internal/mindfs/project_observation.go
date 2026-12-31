package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

func (e *routerToolEnv) projectInspect(turn *ProjectContextTurn) RouterToolSpec {
	var pages ownerEvidencePages
	return RouterToolSpec{Name: "project_inspect", Object: RouterToolTask, Action: "inspect_project", Class: RouterToolRead, Mutability: RouterToolReadOnly,
		Description: "只读。document_receipt 按 request_id 查本项目文档写入结果，未收到请求号时传原 message_id 和 path 查同回合记录，按 next_offset 续页，不重发。history 可按 message_id、task 或时间范围定位项目原文，query 搜关键词，body_offset/answer_offset 续读长正文；around 返回消息邻文。operations 按 task 对账动作和验证结果，integration 按 task 预检合并和回收，resources 看并发占用、冲突和消耗，plan_history 看计划历史。diagnosis 按 task 查询单卡阻塞、回执和下一步。wake 指定 task 时另列独审投递，使用 review_next_before 作为 review_before 单独续页。message_receipt 传 message_id 核对项目主对话答复存档或内部唤醒处理，不能推断用户送达或批准。disposition 查询当前任务处置版本和最后记录；plan 项目计划；pending 未处理审批和问题，worker_questions 汇总在管任务，可按 task 筛选，以 worker_questions_next_offset 续页；approvals 审批记录；events 任务事件，指定 task 可查完成说明（仅作线索）；routing 调度事件；wake 项目主对话唤醒收据；worktrees 工作树；nodes 节点状态、模型与进度时间；runs 执行版本；receipts 节点事件，按 delivery_id 核对纠偏排队和续聊投递，执行结果另验；acceptance 验收证据，review 独立复核，owner_evidence 逐卡核读原要求、完整差异、验证及分歧（按 task 查当前执行，可指定 run_id，按 next_offset 字节偏移顺序读到 snapshot 后用 project_record_acceptance 裁决，可用 page_size 1–48000 调整页长，默认 12000），usage 用量，config 模型和推理档位，schedules 定时检查，check_report 读取当前 Run 的指定节点 JUnit（提供 task、run_id、node_id），check_status 核对原报告是否失效。按 task（ID 或 #编号）过滤，offset 翻页。无记录不能推断执行成功。",
		InputSchema: objectSchema(map[string]any{
			"view":          map[string]any{"type": "string", "enum": []string{"document_receipt", "overview", "history", "operations", "integration", "resources", "plan_history", "diagnosis", "message_receipt", "disposition", "plan", "pending", "approvals", "events", "routing", "wake", "worktrees", "nodes", "runs", "receipts", "acceptance", "review", "owner_evidence", "usage", "config", "schedules", "check_report", "check_status"}},
			"review_before": map[string]any{"type": "integer", "minimum": 0}, "message_id": map[string]any{"type": "string"}, "run_id": map[string]any{"type": "string"}, "node_id": map[string]any{"type": "string"}, "task": projectTaskSelectorSchema(), "offset": map[string]any{"type": "integer", "minimum": 0}, "page_size": map[string]any{"type": "integer", "minimum": 1, "maximum": 48000},
			"path": map[string]any{"type": "string", "minLength": 1}, "request_id": map[string]any{"type": "string", "minLength": 1}, "query": map[string]any{"type": "string"}, "after_time": map[string]any{"type": "string", "format": "date-time"}, "before_time": map[string]any{"type": "string", "format": "date-time"}, "before_seq": map[string]any{"type": "integer", "minimum": 1}, "snapshot_seq": map[string]any{"type": "integer", "minimum": 1}, "around": map[string]any{"type": "integer", "minimum": 0, "maximum": 4},
			"body_offset": map[string]any{"type": "integer", "minimum": 0}, "answer_offset": map[string]any{"type": "integer", "minimum": 0},
			"after_task_number": map[string]any{"type": "integer", "minimum": 0}, "snapshot_task_number": map[string]any{"type": "integer", "minimum": 0},
		}, []string{"view"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var a struct {
				View               string `json:"view"`
				RequestID          string `json:"request_id"`
				Path               string `json:"path"`
				MessageID          string `json:"message_id"`
				Query              string `json:"query"`
				AfterTime          string `json:"after_time"`
				BeforeTime         string `json:"before_time"`
				BeforeSeq          int64  `json:"before_seq"`
				SnapshotSeq        int64  `json:"snapshot_seq"`
				Around             int    `json:"around"`
				BodyOffset         int    `json:"body_offset"`
				AnswerOffset       int    `json:"answer_offset"`
				AfterTaskNumber    int    `json:"after_task_number"`
				SnapshotTaskNumber int    `json:"snapshot_task_number"`
				ReviewBefore       int64  `json:"review_before"`
				RunID              string `json:"run_id"`
				NodeID             string `json:"node_id"`
				Task               string `json:"task"`
				Offset             int    `json:"offset"`
				PageSize           int    `json:"page_size"`
			}
			if err := decodeRouterReadArgs(raw, &a); err != nil {
				return "", err
			}
			if (a.AfterTime != "" || a.BeforeTime != "") && a.View != "history" {
				return "", ErrProjectDialogResultInvalid
			}
			if (a.RunID != "" || a.NodeID != "") && a.View != "check_report" && a.View != "check_status" && a.View != "owner_evidence" && !((a.View == "disposition" || a.View == "diagnosis") && a.NodeID == "") {
				return "", errors.New("INVALID_CHECK_SELECTOR")
			}
			if a.View == "message_receipt" && a.MessageID == "" || a.View != "message_receipt" && a.View != "history" && a.View != "document_receipt" && a.MessageID != "" || a.View == "message_receipt" && (a.Task != "" || a.Offset != 0) {
				return "", ErrProjectDialogResultInvalid
			}
			if a.Offset < 0 || a.ReviewBefore < 0 || (a.ReviewBefore != 0 && (a.View != "wake" || a.Task == "" || a.Offset != 0)) {
				return "", errors.New("INVALID_OFFSET")
			}
			if a.PageSize != 0 && a.View != "owner_evidence" {
				return "", errors.New("INVALID_PAGE_SIZE")
			}
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			store := turn.holder.taskStore()
			if store == nil || store.root.ID != turn.RootID {
				return "", ErrRouterReadCrossProject
			}
			if a.View == "document_receipt" || a.RequestID != "" || a.Path != "" {
				var fields map[string]json.RawMessage
				if a.View != "document_receipt" || json.Unmarshal(raw, &fields) != nil || !turn.LiveProjectOwner(ctx) {
					return "", ErrProjectDialogResultInvalid
				}
				var receipt string
				switch {
				case len(fields) == 2 && a.RequestID != "":
					receipt, err = localDocumentReceipt(ctx, store, turn.Ref, target.auth.ActorID, a.RequestID)
				case (len(fields) == 3 || len(fields) == 4 && fields["offset"] != nil) && a.MessageID != "" && a.Path != "":
					receipt, err = localDocumentReceiptsForMessage(ctx, store, turn.Ref, target.auth.ActorID, a.MessageID, a.Path, a.Offset)
				default:
					return "", ErrProjectDialogResultInvalid
				}
				if err != nil {
					return "", err
				}
				current, err := e.routerReadTargetForTurn()
				if err != nil || current.auth != target.auth || !turn.LiveProjectOwner(ctx) {
					return "", ErrRouterReadUnauthorized
				}
				return receipt, nil
			}
			out := map[string]any{"view": a.View, "project_id": turn.ProjectID, "root_id": turn.RootID, "state": "ok", "as_of": time.Now().UTC()}
			if a.View == "overview" {
				if a.Task != "" || a.MessageID != "" || a.Query != "" || a.AfterTime != "" || a.BeforeTime != "" || a.BeforeSeq != 0 || a.SnapshotSeq != 0 || a.Around != 0 || a.BodyOffset != 0 || a.AnswerOffset != 0 || a.RunID != "" || a.NodeID != "" || a.ReviewBefore != 0 || a.PageSize != 0 {
					return "", ErrProjectDialogResultInvalid
				}
				if a.Offset != 0 || a.AfterTaskNumber < 0 || a.SnapshotTaskNumber < 0 {
					return "", ErrProjectDialogResultInvalid
				}
				return projectOverviewRead(ctx, turn, store, a.AfterTaskNumber, a.SnapshotTaskNumber, out)
			}
			if a.View == "history" {
				if a.Offset != 0 || a.RunID != "" || a.NodeID != "" || a.PageSize != 0 || a.ReviewBefore != 0 || a.AfterTaskNumber != 0 || a.SnapshotTaskNumber != 0 {
					return "", ErrProjectDialogResultInvalid
				}
				return projectHistoryRead(ctx, turn, store, projectHistoryArgs{MessageID: a.MessageID, Task: a.Task, Query: a.Query, AfterTime: a.AfterTime, BeforeTime: a.BeforeTime, BeforeSeq: a.BeforeSeq, SnapshotSeq: a.SnapshotSeq, Around: a.Around, BodyOffset: a.BodyOffset, AnswerOffset: a.AnswerOffset})
			}
			taskID := ""
			if a.Task != "" {
				opts, err := projectTaskFilter(a.Task)
				if err != nil {
					return "", err
				}
				mainScope := projectDialogMainBinding(turn)
				opts.projectMain = &mainScope
				tasks, err := store.ListTasks(ctx, opts)
				if err != nil {
					return "", errors.New("TASK_LOOKUP_UNAVAILABLE")
				}
				if len(tasks) != 1 {
					out["state"] = "not_found"
					return marshalRouterToolJSON(out)
				}
				taskID = tasks[0].ID
				out["task_id"] = taskID
			}
			var query string
			params := []any{turn.RootID, taskID, taskID}
			switch a.View {
			case "operations", "integration", "resources", "plan_history":
				return projectManagementRead(ctx, turn, store, taskID, a.View, a.Offset, out)
			case "message_receipt":
				if err := projectMessageReceipt(ctx, turn.holder.service, store, projectDialogMainBinding(turn), a.MessageID, out); err != nil {
					return "", err
				}
				return marshalRouterToolJSON(out)
			case "disposition", "diagnosis":
				if taskID == "" || a.NodeID != "" || a.Offset != 0 {
					return "", ErrProjectActionSubmitInvalid
				}
				task, err := readAcceptanceTask(ctx, store, taskID)
				if err != nil {
					return "", err
				}
				run, _, err := turn.holder.service.runflowForTask(ctx, store, taskID)
				if err != nil {
					return "", err
				}
				if a.RunID != "" && a.RunID != runIDOf(run) {
					return "", ErrProjectCutoverTargetMismatch
				}
				out["run_id"] = runIDOf(run)
				if a.View == "diagnosis" {
					err = projectCloseoutDiagnosis(ctx, turn.holder.service, store, task, run, out)
				} else {
					err = projectDispositionReadout(ctx, turn.holder.service, store, task, run, out)
				}
				if err != nil {
					return "", err
				}
				return marshalRouterToolJSON(out)
			case "owner_evidence":
				if taskID == "" || a.NodeID != "" || !turn.holder.service.taskPilotStatus(ctx, projectDialogMainBinding(turn), taskID).Eligible {
					return "", ErrProjectDialogActionNotPiloted
				}
				if a.RunID == "" {
					run, err := projectBoundRun(ctx, store, taskID)
					if err != nil || run == nil {
						return "", ErrProjectCutoverTargetMismatch
					}
					a.RunID = run.ID
				}
				return pages.inspect(ctx, turn.holder.service, store, taskID, a.RunID, a.Offset, a.PageSize)
			case "check_report", "check_status":
				if taskID == "" || !projectHintID(a.RunID) || !projectHintID(a.NodeID) || a.Offset != 0 {
					return "", errors.New("CHECK_REQUIRES_TASK_RUN_NODE")
				}
				svc := turn.holder.service
				main := projectDialogMainBinding(turn)
				if !svc.taskPilotStatus(ctx, main, taskID).Eligible {
					return "", ErrProjectDialogActionNotPiloted
				}
				observe := svc.ProjectCheckStatus
				if a.View == "check_report" {
					observe = svc.ObserveProjectCheck
				}
				item, err := observe(ctx, turn.RootID, turn.ProjectID, taskID, a.RunID, a.NodeID)
				if err != nil {
					return "", errors.New("CHECK_REPORT_UNAVAILABLE")
				}
				if _, err := e.routerReadTargetForTurn(); err != nil {
					return "", err
				}
				if !svc.taskPilotStatus(ctx, main, taskID).Eligible {
					return "", ErrProjectDialogActionNotPiloted
				}
				item.TaskBaseline.Root, item.NodeBaseline.Root = "", ""
				if item.Stale {
					item.StaleReason = "recheck run, node, worktree and report"
				}
				out["report"] = item
				return marshalRouterToolJSON(out)
			case "review", "usage", "config":
				return projectTurnEvidence(ctx, turn, store, a.View, taskID, a.Offset, out)
			case "schedules":
				query = `SELECT e.id event_id,e.task_id,e.run_id,e.status,json_extract(e.payload_json,'$.due') due_unix,e.completed_at FROM router_events e JOIN tasks t ON t.id=e.task_id AND t.root_id=e.root_id WHERE t.root_id=? AND (?='' OR t.id=?) AND e.kind='scheduled_check' ORDER BY e.created_at DESC,e.id DESC`
			case "plan":
				if taskID != "" || a.Offset != 0 {
					return "", errors.New("PLAN_IS_PROJECT_SCOPED")
				}
				plan, err := store.ProjectPlan(ctx, projectDialogMainBinding(turn))
				if err != nil {
					return "", errors.New("PLAN_UNAVAILABLE")
				}
				plan.Goal, _ = redactRouterReadContent(plan.Goal)
				plan.Stage, _ = redactRouterReadContent(plan.Stage)
				plan.Roadmap, _ = redactRouterReadContent(plan.Roadmap)
				out["plan"] = plan
				return marshalRouterToolJSON(out)
			case "events":
				if taskID != "" {
					query = `SELECT e.id event_id,e.task_id,e.type,e.created_at,
	 CASE WHEN e.type='completed' AND json_valid(e.payload_json) THEN substr(CASE WHEN json_type(e.payload_json,'$.reason')='text' THEN json_extract(e.payload_json,'$.reason') ELSE '' END,1,2048) END completion_reason,
	 CASE WHEN e.type='completed' THEN 'untrusted_claim' ELSE '' END reason_trust
	 FROM task_events e JOIN tasks t ON t.id=e.task_id
 WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY e.created_at DESC,e.id DESC`
				} else {
					query = `SELECT e.id event_id,e.task_id,e.type,e.created_at FROM task_events e JOIN tasks t ON t.id=e.task_id WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY e.created_at DESC,e.id DESC`
				}
			case "routing":
				query = `SELECT e.id event_id,e.task_id,e.run_id,e.kind,e.status,e.turn_id,e.created_at,e.completed_at FROM router_events e JOIN tasks t ON t.id=e.task_id AND t.root_id=e.root_id WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY e.created_at DESC,e.id DESC`
			case "pending", "approvals":
				user := turn.holder.service.ApprovalUser()
				if user == "" {
					return "", errors.New("APPROVAL_ACCOUNT_UNAVAILABLE")
				}
				if a.View == "pending" {
					if err := projectPendingWorkerQuestions(ctx, turn, store, taskID, user, a.Offset, out); err != nil {
						return "", errors.New("WORKER_QUESTIONS_UNAVAILABLE")
					}
				}
				params = append(params, user)
				query = `SELECT a.id approval_id,a.task_id,a.runflow_id run_id,a.node_id,a.kind,a.action_kind,a.status,a.decision_id,a.decided_by,a.created_at,a.decided_at,a.execution_claimed_at,a.executed_at,a.execution_unknown_at,
 CASE WHEN a.action_kind LIKE 'project.%' THEN coalesce(
 CASE WHEN json_valid(a.execution_result_json) THEN nullif(json_extract(a.execution_result_json,'$.action_id'),'') END,
 CASE WHEN json_valid(a.action_payload_json) THEN json_extract(a.action_payload_json,'$.action_id') END) END action_id,
 CASE WHEN a.action_kind LIKE 'project.%' AND json_valid(a.execution_result_json) THEN json_extract(a.execution_result_json,'$.run_id') END result_run_id FROM pending_asks a JOIN tasks t ON t.id=a.task_id AND t.root_id=a.root_id WHERE t.root_id=? AND (?='' OR t.id=?) AND a.user_id=?`
				if a.View == "pending" {
					query += ` AND a.status IN ('pending','answering','approved','executing','execution_unknown')`
				} else {
					query += ` AND a.kind='approval'`
				}
				query += ` ORDER BY a.created_at DESC,a.id DESC`
			case "wake":
				if taskID != "" && a.Offset == 0 {
					deliveries, next, err := projectReviewDeliveryPage(ctx, store, taskID, a.ReviewBefore)
					if err != nil {
						out["review_delivery_state"] = "unknown"
					} else {
						out["review_deliveries"] = deliveries
						out["review_deliveries_truncated"] = next != 0
						out["review_next_before"] = next
					}
					if a.ReviewBefore != 0 {
						return marshalRouterToolJSON(out)
					}
				}
				// Use only the inbox of this exact main binding. Do not read other chat subscribers.
				params = []any{turn.RootID, turn.ProjectID, projectDialogMainBinding(turn).SessionKey, turn.Ref.Revision, turn.Ref.RootInstance, turn.OwnerID, taskID, taskID}
				query = `SELECT i.request_id,i.turn_id,i.state receipt_state,i.received_at,i.consumed_at,i.processed_at,
 json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.event_id') event_id,
 json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.node_run_id') node_run_id,
 json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.attempt') attempt,
 json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.version') version,
 json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.at') at,
 json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.task_id') task_id,json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.run_id') run_id,json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.reason') reason,json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.ask_id') ask_id
 FROM (SELECT *,CASE WHEN json_valid(payload_json) THEN payload_json ELSE '{}' END payload FROM project_inbox_messages) i,json_each(i.payload,'$.events') ev
 WHERE i.root_id=? AND i.project_id=? AND i.session_key=? AND i.binding_version=? AND i.task_id=''
 AND json_extract(i.payload,'$.kind')='project_task_event' AND json_extract(i.payload,'$.root_instance')=? AND json_extract(i.payload,'$.owner_id')=?
 AND (?='' OR json_extract(CASE WHEN ev.type='object' THEN ev.value ELSE '{}' END,'$.task_id')=?) ORDER BY i.received_at DESC,i.request_id,ev.key`
			case "runs":
				query = `SELECT r.task_id,r.id run_id,t.status task_status,cast(EXISTS(SELECT 1 FROM task_execution_engines e WHERE e.task_id=t.id AND e.runflow_id=r.id) as text) current_binding,cast(r.revision as text) revision,r.workflow_id,r.graph_hash,r.created_at,r.updated_at FROM runflows r JOIN tasks t ON t.id=r.task_id WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY r.created_at DESC,r.id DESC`
			case "nodes":
				query = `SELECT r.task_id,r.id run_id,n.id node_run_id,n.node_id,n.agent,n.model,n.status,n.pending_reason,cast(n.execution_gen as text) execution_gen,n.worktree_id,n.not_before,n.started_at,n.last_output_at,n.finished_at,n.updated_at FROM runflow_nodes n JOIN runflows r ON r.id=n.run_id JOIN tasks t ON t.id=r.task_id WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY n.updated_at DESC,n.id DESC`
			case "receipts":
				query = `SELECT r.task_id,e.run_id,e.node_run_id,e.node_id,e.type,cast(e.seq as text) seq,e.created_at,
 CASE WHEN json_valid(e.payload_json) THEN CASE WHEN json_type(e.payload_json,'$.execution_gen')='integer'
 THEN cast(json_extract(e.payload_json,'$.execution_gen') AS text) END END execution_gen,
 CASE WHEN e.type IN ('node_correction_queued','node_correction_delivered') AND json_valid(e.payload_json)
 THEN json_extract(e.payload_json,'$.delivery_id') END delivery_id FROM runflow_events e JOIN runflows r ON r.id=e.run_id JOIN tasks t ON t.id=r.task_id WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY e.created_at DESC,e.run_id,e.seq DESC`
			case "acceptance":
				if taskID != "" {
					if recovery := turn.holder.service.TaskAcceptanceRecovery(ctx, turn.RootID, taskID); recovery != nil {
						out["recovery"] = recovery
					}
				}
				query = `SELECT a.task_id,a.run_id,a.node_id,a.status,a.id item_id,a.evidence_class,a.evidence_ref,a.updated_at FROM task_acceptance_items a JOIN tasks t ON t.id=a.task_id WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY a.updated_at DESC,a.id`
			case "worktrees":
				query = `SELECT w.task_id,w.worktree_id,w.branch,w.state,w.node_run_id FROM task_worktrees w JOIN tasks t ON t.id=w.task_id WHERE t.root_id=? AND (?='' OR t.id=?) ORDER BY w.updated_at DESC,w.task_id,w.worktree_id`
			default:
				return "", errors.New("UNKNOWN_VIEW")
			}
			if a.View != "wake" {
				query = visibleTasksCTE + strings.ReplaceAll(query, "JOIN tasks t ON", "JOIN visible_tasks t ON")
				params = scopedTaskArgs(projectDialogMainBinding(turn), params)
			}
			rows, err := store.db.QueryContext(ctx, query+" LIMIT 21 OFFSET ?", append(params, a.Offset)...)
			if err != nil {
				return "", errors.New("PROJECT_LEDGER_UNAVAILABLE")
			}
			defer rows.Close()
			names, err := rows.Columns()
			if err != nil {
				return "", err
			}
			items := []map[string]string{}
			for rows.Next() {
				if len(items) == 20 {
					out["next_offset"] = a.Offset + 20
					break
				}
				values := make([]any, len(names))
				ptr := make([]any, len(values))
				for i := range ptr {
					ptr[i] = &values[i]
				}
				if err := rows.Scan(ptr...); err != nil {
					return "", errors.New("PROJECT_LEDGER_UNAVAILABLE")
				}
				row := map[string]string{}
				for i, k := range names {
					if v, ok := values[i].(string); ok && v != "" {
						if k == "evidence_ref" && routerReadSensitivePath(v) {
							continue
						}
						clean, _ := redactRouterReadContent(strings.TrimSpace(v))
						row[k], _ = truncateRouterReadContent(clean, 180)
					}
				}
				items = append(items, row)
			}
			if rows.Err() != nil {
				return "", errors.New("PROJECT_LEDGER_UNAVAILABLE")
			}
			if a.View == "pending" || a.View == "approvals" {
				if err := rows.Close(); err != nil {
					return "", errors.New("PROJECT_LEDGER_UNAVAILABLE")
				}
				projectControlDetails(ctx, store, turn, items)
			}
			out["items"] = items
			out["truncated"] = out["next_offset"] != nil || out["worker_questions_next_offset"] != nil
			return marshalRouterToolJSON(out)
		}}
}

// Enrich only visible control records. Older stores may not have a decision
// snapshot. Never return the actual instruction, answers or claim token.
func projectControlDetails(ctx context.Context, store *TaskStore, turn *ProjectContextTurn, items []map[string]string) {
	for _, item := range items {
		if item["action_kind"] != "project.control_node" && item["action_kind"] != "project.control_run" {
			continue
		}
		action := item["action_id"]
		if action == "" || item["decision_id"] != ProjectActionIntentRequestID(action) {
			continue
		}
		var snap projectActionSnapshot
		var hash, claimed string
		err := store.db.QueryRowContext(ctx, `SELECT s.decision_id,s.expected_version,s.payload_json,json_extract(a.action_precondition_json,'$.snapshot_hash'),coalesce(c.created_at,'')
 FROM pending_asks a JOIN project_action_snapshots s ON s.request_id=a.decision_id
 LEFT JOIN project_task_cutover_claims c ON c.root_id=a.root_id AND c.task_id=a.task_id AND c.effect_id=?
 WHERE a.id=? AND a.decision_id=? AND a.root_id=? AND a.task_id=? AND a.user_id=? AND json_extract(a.action_payload_json,'$.action_id')=?`,
			action, item["approval_id"], item["decision_id"], turn.RootID, item["task_id"], turn.holder.service.ApprovalUser(), action).Scan(&snap.DecisionID, &snap.ExpectedVersion, &snap.Payload, &hash, &claimed)
		var p projectCloseoutProposal
		if err != nil || hash != projectPayloadHash(snap.Payload) || json.Unmarshal([]byte(snap.Payload), &p) != nil ||
			p.Ref.RootID != turn.RootID || p.Ref.ProjectID != turn.ProjectID || p.Args.TaskID != item["task_id"] ||
			p.Version != snap.ExpectedVersion || p.Decision != snap.DecisionID || p.Args.ActionSeq == nil || p.actionID() != action ||
			"project."+p.Kind != item["action_kind"] || p.Args.RunID == "" || item["run_id"] != "" && item["run_id"] != p.Args.RunID {
			continue
		}
		if p.Kind == "control_node" {
			switch p.Args.Operation {
			case "send", "resume", "reconcile", "interrupt":
			default:
				continue
			}
			item["operation"] = p.Args.Operation
			item["node_run_id"] = p.Args.NodeRunID
		} else if c := p.Args.Control; c != nil {
			switch c.Mode {
			case "edit", "pause", "resume", "answer":
			default:
				continue
			}
			item["mode"] = c.Mode
		}
		item["run_id"] = p.Args.RunID
		if claimed != "" {
			item["claim_created_at"] = claimed
		}
	}
}
