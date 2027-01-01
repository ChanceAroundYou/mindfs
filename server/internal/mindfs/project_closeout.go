package mindfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"slices"
	"strconv"
	"strings"
)

type projectCloseoutArgs struct {
	Management      *projectManagement    `json:"management,omitempty"`
	ReportMessageID string                `json:"report_message_id,omitempty"`
	Disposition     *projectDisposition   `json:"disposition,omitempty"`
	RepairSource    *projectRepairSource  `json:"repair_source,omitempty"`
	OwnerDecision   *ownerDecision        `json:"owner_decision,omitempty"`
	DeliveryFiles   []string              `json:"delivery_files,omitempty"`
	DependencyFiles []string              `json:"dependency_files,omitempty"`
	RetryOf         string                `json:"retry_of,omitempty"`
	DirectReply     bool                  `json:"direct_reply,omitempty"`
	DirectFiles     []string              `json:"direct_files,omitempty"`
	Control         *projectRunControl    `json:"control,omitempty"`
	Reviewer        *RouterSelection      `json:"reviewer,omitempty"`
	At              string                `json:"at,omitempty"`
	Reason          string                `json:"reason,omitempty"`
	Operation       string                `json:"operation,omitempty"`
	NodeRunID       string                `json:"node_run_id,omitempty"`
	Instruction     string                `json:"instruction,omitempty"`
	ActionSeq       *int                  `json:"action_seq"`
	TaskID          string                `json:"task_id"`
	Task            string                `json:"task,omitempty"`
	RunID           string                `json:"run_id"`
	Items           []AcceptanceItemInput `json:"items,omitempty"`
	Summary         string                `json:"summary,omitempty"`
}

func attachProjectCloseoutTools(in *ProjectContextRunInput, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot) error {
	for _, kind := range []string{"disposition", "record_acceptance", "complete_task", "archive_task", "request_repair", "control_node", "review", "schedule_check", "control_run", "manage"} {
		name := "project_" + kind
		for _, existing := range in.Tools {
			if existing.Name == name {
				return fmt.Errorf("project closeout: duplicate tool %s", name)
			}
		}
		if kind == "disposition" && !hasDispositionTarget(turn, pilot) {
			continue
		}
		properties := map[string]any{
			"action_seq": map[string]any{"type": "integer", "minimum": 0},
			"task_id":    map[string]any{"type": "string"},
			"task":       map[string]any{"type": "string", "description": "任务 #编号或 ID"},
			"run_id":     map[string]any{"type": "string", "description": "任务当前 Run 的精确 ID"},
		}
		required := []string{}
		if kind == "record_acceptance" {
			properties["owner_decision"] = ownerDecisionSchema()
			properties["items"] = map[string]any{"type": "array", "items": objectSchema(map[string]any{
				"node_id": map[string]any{"type": "string"}, "text": map[string]any{"type": "string"},
				"evidence_class": map[string]any{"type": "string", "enum": []string{"artifact", "independent_verification"}},
				"evidence_ref":   map[string]any{"type": "string"},
			}, []string{"text", "evidence_class"})}
			required = append(required, "items")
		}
		description := "对指定任务和当前 Run 执行" + kind + "。验收与完成必须有可核验的证据，归档只允许终态。"
		if kind == "manage" {
			properties["management"] = projectManagementSchema()
			required = append(required, "management")
			description = "原控制或返修结果未知时，负责人可传 task 和 management={op:reconcile_action,approval_id:原审批号} 仅核对原回执，不重放、不新增审批。收到 worker_resource 事件后核对资料目录、用途及读写范围。普通资料用 management={op:allow_resource/deny_resource/revoke_resource,request_id:原请求号,entry:理由}，高风险拒绝并交用户。多卡写入用 management={op:batch_write,writes:[{request_id,task,op:complete_task,run_id,summary},{request_id,task,op:archive_task,run_id}]}，每项稳定 request_id；逐项原收据回查，未知不重放，明确失败的新尝试用新号。紧随的同卡归档只在完成已处理后执行。多卡只对账用 management={op:reconcile_actions,actions:[{task,approval_id}]}，不传顶层 task，逐项核实。其他操作按 task 提案，management.op 选 verify（check 固定项）、merge/reclaim（工作树）、update（edit 任务计划）、cancel_check/reschedule（event_id，改期带 at）、decision/risk/milestone（项目计划 version 和 entry）。检查结果查 project_inspect operations，授权与执行分开。"
		}
		if kind == "disposition" {
			properties["disposition"] = dispositionSchema()
			required = append(required, "disposition")
			description = "负责人例外处置。先查 project_inspect(view=disposition,task) 的 disposition_version，传 disposition.version、kind、basis、evidence、risk。force_close 由负责人免审批强制完成并归档空闲卡，可越过复核、缺证和缺汇报，basis 写理由，evidence 写已有事实（可写无），risk 列未验证项。保留验收和 Git 现状。risk 留风险，external_verified 核对同项目另一任务的已提交报告（related_task_id、report、commit、evidence 引用包含本卡编号或 ID 的单行原文），均不代替正式验收。superseded 需 related_task_id，terminated 需明确终止依据，仅空闲任务经用户批准后按取消收尾，另行归档。禁止把暂时缺证当终止。"
		}
		if kind == "request_repair" {
			description += "已结束且无待答的 blocked 节点可用本工具显式接续。首次无来源接续保留失败独审结论，不能据此验收。系统可自动定位唯一顶层 Agent 和当前有效的负责人或复核来源。其他返修请传 repair_source，引用新用户消息 ID，或同任务内依赖成功/失败事件的 run ID 与 seq；依赖须为直接前置且输出非空，失败节点输出须有 counterexample 的 command、input、actual。独立复核发现实质缺陷时使用 project_inspect(review) 返回的 review_defect 来源。相同来源内容不能重复派发。"
			description += "原执行已明确返回 blocked 且没有待答、审批或其他执行时，依赖解除后可携带核实依据请求原节点继续。"
		}
		if kind == "record_acceptance" {
			description += "仅提交 owner_decision 时先读 project_inspect(view=owner_evidence)，填 outcome、原样返回的 snapshot、basis。无 snapshot 不得自行构造。无既往负责人裁决且已通过有效独审时，按验收条件先判断能否直接 project_complete_task。complete 登记产物，缺少有效独审时附已提交报告 report 和命令、结果原行 command/result，再调 project_complete_task。repair 须在 checks.requirements 填 status=defect 和具体 basis。supplement 补证、repair 返修、block 保留阻塞使用空 items，实际返修另走 project_request_repair。非文件成果先经 project_review，再使用 nonfile_evidence 的 node_id 和 evidence_ref 登记 independent_verification。"
		}
		if kind == "complete_task" || kind == "record_acceptance" {
			description += "核对实物及用户指定的凭据，缺项勿完成。符合要求的普通文档或已审交付可直接申请完成。普通代码可用 owner_decision 核实；高风险或明确要求独审时须有有效独审。工具错误不算缺陷或通过。"
		}
		if kind == "control_run" {
			properties["control"] = projectRunControlSchema()
			required = append(required, "control", "run_id")
			description = "按当前 run_id 和 revision 操作。 pause 暂停、resume 恢复已暂停运行、edit 可传 node_id 和 profile（agent/model/effort 中需改的项）预设下一次配置，不打断、不启动。配置已相同返回 unchanged，无需重复提交。结构编辑提供完整 graph，两种写法互斥、answer 回答 Worker 问题（ask_id 和 answers）。不能回答审批。"
		}
		if kind == "review" {
			properties["report_message_id"] = map[string]any{"type": "string", "description": "可选。当前 Run 的单卡工作台汇报原消息号。仅作答复已存档的辅助证据，不证明送达或批准。须先核对 message_receipt。"}
			properties["delivery_files"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "当前 Run 的完整 Git 交付文件相对路径，须含全部 file_exists。范围不清时省略，按整个提交复核。"}
			properties["dependency_files"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "交付所依赖的其他文件，逐项复核，不登记为产物。"}
			properties["retry_of"] = map[string]any{"type": "string", "description": "仅用于经用户确认的同条件重试，传已确认失败的原复核 action_id。未知回执或工具失败需要新复核时，直接按当前范围再次调用 project_review，不传 retry_of。"}
			properties["direct_reply"] = map[string]any{"type": "boolean", "description": "历史对话仅交付回复正文时设为 true，须由用户确认不含代码或文件交付。"}
			properties["direct_files"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "无 Run 历史对话的文件交付必填，列出要复核的相对文件路径。"}
			properties["reviewer"] = objectSchema(map[string]any{
				"agent":  map[string]any{"type": "string", "enum": []string{"codex"}},
				"model":  map[string]any{"type": "string", "description": "已配置的独立复核模型 ID，遵守用户约定"},
				"effort": map[string]any{"type": "string", "enum": []string{"low", "medium", "high", "xhigh", "max"}},
			}, []string{"agent", "model", "effort"})
			required = append(required, "reviewer")
			description = "由独立只读复核者核对当前 Run 的 Git 提交和已确认的非文件成果。受理后异步执行，必须查询 project_inspect 的 review 结果。"
		}
		if kind == "schedule_check" {
			properties["at"] = map[string]any{"type": "string", "description": "RFC3339，含时区"}
			properties["reason"] = map[string]any{"type": "string"}
			required = append(required, "at", "reason")
			description = "为当前 Run 安排一次有明确原因的未来检查。优先等待已有事件，无变化不轮询。"
		}
		if kind == "control_node" {
			properties["operation"] = map[string]any{"type": "string", "enum": projectNodeOperations}
			required = append(required, "operation")
			description = "先查 project_inspect(nodes)，对当前 Run 中指定的节点执行一项操作。send 在运行中排队，节点成功后另起续聊投递，会再次调用模型；首次无来源按返修防重处理，后续须提供 repair_source，执行结果须另验。interrupt 请求打断当前回合，待节点可重试后用 resume 携指令恢复，reconcile 核对节点状态投影。"
		}
		if kind == "request_repair" || kind == "control_node" {
			properties["repair_source"] = objectSchema(map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"user_message", "dependency", "failure", "review_missing", "review_defect", "owner_repair"}}, "id": map[string]any{"type": "string"}, "seq": map[string]any{"type": "integer"}}, []string{"kind", "id"})
			description += "已生效的负责人返修决定可用 project_inspect(review) 返回的 owner_repair 来源，id 为原裁决 action_id。同版不重复派发。"
			description += "纯缺证时仅使用 project_inspect(review) 返回的 repair_source（review_missing 和复核 action_id）定向补证。同卡同一缺证事实不得重复补证，新核实的不同缺证事实可补证；不计缺陷返修额度，仍须通过权限、版本和证据校验。用户消息须精确指明本卡，可用单一 #编号。"
			properties["node_run_id"] = map[string]any{"type": "string", "description": "本次 Run 的节点执行行 ID，非图节点名"}
			properties["instruction"] = map[string]any{"type": "string", "description": "发送给 Worker 的完整指令或操作原因，用户审批时可见"}
			if kind == "control_node" {
				description += "本轮精确查 project_tasks 得到 single_worker 时可省 node_run_id，绑定变化需刷新。多节点明确指定执行行。"
			}
			required = append(required, "instruction")
		}
		if kind == "complete_task" {
			properties["summary"] = map[string]any{"type": "string"}
			required = append(required, "summary")
		}
		if directReviewScope(kind) {
			description += "历史对话无 Run 时先用 direct_files 复核，完成时自动登记原清单，已登记项优先。"
		}
		description += "用 task（#编号或 ID）或 task_id。序号自动分配，除 control_run 外可省当前 run_id。根据实际回执继续，仅在 approval_requested 时等待原卡决定。"
		in.Tools = append(in.Tools, RouterToolSpec{Name: name, Description: description, Object: RouterToolTask, Action: kind, Class: RouterToolWrite, Mutability: RouterToolMutable, InputSchema: objectSchema(properties, required), Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			return executeProjectCloseout(ctx, turn, store, pilot, kind, raw)
		}})
	}
	return nil
}
func executeProjectCloseout(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, kind string, raw json.RawMessage) (string, error) {
	bound, ok := ProjectContextTurnFromContext(ctx)
	if !ok || bound != turn || turn == nil {
		return "", errors.New("project closeout: tool invoked outside bound turn")
	}
	var args projectCloseoutArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", err
	}
	if dec.Decode(new(any)) != io.EOF || args.ActionSeq != nil && *args.ActionSeq < 0 {
		return "", ErrProjectActionSubmitInvalid
	}
	if kind == "manage" && args.Management != nil && args.Management.Op == "batch_write" {
		return executeProjectBatchWrites(ctx, turn, store, pilot, args)
	}
	if kind == "manage" && args.Management != nil && args.Management.Op == "reconcile_actions" {
		return reconcileProjectBatch(ctx, turn, store, pilot, args)
	}
	turn.actionMu.Lock()
	defer turn.actionMu.Unlock()
	validationErr := turn.ValidateToolCall(ctx, "project_"+kind)
	if validationErr != nil && !errors.Is(validationErr, ErrProjectContextAuthVersionStale) {
		return "", validationErr
	}
	if err := verifyProjectTurnBindingForReplay(ctx, store, turn, validationErr != nil); err != nil {
		return "", err
	}
	if err := prepareCloseoutSelector(ctx, store, turn, kind, &args); err != nil {
		return "", err
	}
	svc := turn.holder.service
	if turn.dialogTargets != nil || turn.liveProjectTargets {
		pilot = turn.projectTarget(ctx, args.TaskID)
		if pilot == nil {
			return "", ErrProjectDialogActionNotPiloted
		}
	}
	state, err := validateProjectDialogActionTarget(ctx, store, svc, pilot, projectDialogMainBinding(turn), args.TaskID)
	if err != nil {
		return "", err
	}
	if err := verifyStoredProjectBinding(ctx, store, turn.Ref, turn.OwnerID, args.TaskID); err != nil {
		return "", err
	}
	if !turn.hasApprovalFor(ctx, pilot) {
		return "", ErrProjectActionNotAuthorized
	}
	if kind == "disposition" && !durableDispositionTarget(pilot) {
		return "", ErrProjectActionNotAuthorized
	}
	if kind == "manage" && args.Management != nil && args.Management.Op == "reconcile_action" {
		if validationErr != nil {
			return "", validationErr
		}
		return reconcileProjectAction(ctx, turn, store, pilot, state, args)
	}
	if kind == "manage" && args.Management != nil && strings.HasSuffix(args.Management.Op, "_resource") && validationErr == nil {
		return resourceDecision(ctx, turn, store, args)
	}
	seq := *args.ActionSeq
	id := turn.TurnID + ":closeout:" + strconv.Itoa(seq)
	id = projectBatchDecision(ctx, turn, id)
	proposal := projectCloseoutProposal{
		Ref: turn.Ref, Owner: turn.OwnerID, Kind: kind, Args: args,
		Generation: state.Generation, Version: turn.AuthorizationVersion(), Decision: id,
		BackgroundArchive: kind == "archive_task" && turn.background && turn.ContextKey == ProjectMainContextKey,
	}
	if reply, found, err := priorCloseoutReceipt(ctx, store, proposal, pilot.ActorID); err != nil || found {
		return reply, err
	}
	if validationErr != nil {
		return "", validationErr
	}
	snapshot := implicitWorkerSnapshot(ctx, kind, args)
	if err := applyCloseoutDefaults(ctx, svc, store, kind, &args); err != nil {
		return "", err
	}
	if err := normalizeProjectCloseout(kind, &args); err != nil {
		return "", err
	}
	proposal.Args = args
	if err := checkManagementPlan(ctx, store, proposal); err != nil {
		return "", err
	}
	_, currentRun, stamp, err := checkProjectCloseout(ctx, svc, store, turn.RootID, kind, args)
	if errors.Is(err, errProjectProfileUnchanged) {
		return marshalRouterToolJSON(map[string]any{"state": "unchanged", "started": false, "changed": false, "run_id": args.RunID, "revision": args.Control.Revision, "node_id": args.Control.NodeID})
	}
	if err != nil {
		return "", err
	}
	if err := validateWorkerSnapshot(ctx, snapshot, args.TaskID, stamp); err != nil {
		return "", err
	}
	if kind == "review" {
		// A different turn must not create a second approval while the first
		// action is unresolved. Exact replays returned their receipt above.
		var open bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_asks
 WHERE root_id=? AND task_id=? AND user_id=? AND action_kind='project.review'
 AND status IN ('pending','approved','executing','execution_unknown'))`, turn.RootID, args.TaskID, pilot.ActorID).Scan(&open); err != nil {
			return "", err
		}
		if open {
			return "", ErrProjectActionSubmitUnknown
		}
		if reply, err := projectPriorReview(ctx, svc, turn.RootID, args, stamp); err != nil || reply != "" {
			return reply, err
		}
	}
	proposal.Stamp = stamp
	proposal.HasWriteReceipt = kind == "request_repair" || kind == "control_run" && args.Control.Mode == "edit" ||
		kind == "control_node" && args.Operation == "reconcile"
	if kind == "control_run" && args.Control.Profile != nil {
		// A profile patch cannot change any node type. The original graph
		// determines the approval policy, including nested high-risk nodes.
		proposal.RoutineEdit = currentRun != nil && routineProjectGraph(currentRun.Graph)
	}
	data, err := json.Marshal(proposal)
	if err != nil {
		return "", err
	}
	action := proposal.actionID()
	revoked, err := projectActionRevoked(ctx, store, turn.Ref, action)
	if err != nil {
		return "", err
	}
	if revoked {
		return "", ErrProjectActionStopped
	}
	snap := projectActionSnapshot{id, proposal.Version, string(data)}
	markProjectBatchSubmitted(ctx, turn)
	intent, err := recordProjectActionAuthorizationIntent(ctx, store, turn, action, projectActionIntentContext{
		Scope: kind, Snapshot: snap, Pilot: pilot, TaskID: args.TaskID, GraphDigest: projectPayloadHash(snap.Payload),
		ActionSeq: seq, CutoverGeneration: state.Generation,
	})
	if err != nil {
		return "", err
	}
	err = svc.requestProjectActionApproval(ctx, store, intent, snap)
	var completed *projectOwnerResult
	if errors.As(err, &completed) {
		data, marshalErr := json.Marshal(completed)
		return string(data), marshalErr
	}
	var ask *projectApprovalRequested
	if !errors.As(err, &ask) {
		if err == nil {
			err = ErrProjectActionNotAuthorized
		}
		return "", err
	}
	return closeoutResponse(ask, "approval_requested", false)
}
func closeoutResponse(ask *projectApprovalRequested, state string, processed bool, runID ...string) (string, error) {
	var run string
	if processed && len(runID) > 0 {
		run = runID[0]
	}
	reply, err := json.Marshal(struct {
		*projectApprovalRequested
		State     string `json:"state"`
		Started   bool   `json:"started"`
		Processed bool   `json:"processed"`
		RunID     string `json:"run_id,omitempty"`
	}{ask, state, false, processed, run})
	return string(reply), err
}
func normalizeProjectCloseout(kind string, a *projectCloseoutArgs) error {
	if a.ActionSeq == nil || *a.ActionSeq < 0 || strings.TrimSpace(a.TaskID) == "" || a.RunID != strings.TrimSpace(a.RunID) || a.RunID == "" && kind != "disposition" && kind != "manage" && !directReviewScope(kind) || (kind != "review" || a.RunID != "") && (a.DirectFiles != nil || a.DirectReply) || a.DirectReply && a.DirectFiles != nil || !isCloseoutScope(kind) {
		return ErrProjectActionSubmitInvalid
	}
	if a.ReportMessageID != "" {
		a.ReportMessageID = strings.TrimPrefix(a.ReportMessageID, "dialog:")
		if kind != "review" || a.RunID == "" || !projectHintID(a.ReportMessageID) {
			return ErrProjectActionSubmitInvalid
		}
	}
	if (kind == "disposition") != (a.Disposition != nil) {
		return ErrProjectActionSubmitInvalid
	}
	if (kind == "manage") != (a.Management != nil) {
		return ErrProjectActionSubmitInvalid
	}
	if a.Management != nil {
		if err := a.Management.validate(); err != nil {
			return err
		}
	}
	if a.Disposition != nil {
		if err := a.Disposition.validate(a.TaskID); err != nil {
			return err
		}
	}
	if a.RepairSource != nil && a.RepairSource.Kind == "review_missing" {
		const limit = "仅补充核验所需的证据或报告，禁止修改交付内容、扩大范围或重跑业务动作。若无法仅补证，请停止并说明。\n"
		if strings.TrimSpace(a.Instruction) == "" {
			return ErrProjectActionSubmitInvalid
		}
		if !strings.HasPrefix(a.Instruction, limit) {
			a.Instruction = limit + a.Instruction
		}
	}
	if a.RepairSource != nil && kind != "request_repair" && (kind != "control_node" || a.Operation != "send" && a.Operation != "resume") {
		return ErrProjectActionSubmitInvalid
	}
	if (kind != "review" || a.RunID == "") && (a.DeliveryFiles != nil || a.DependencyFiles != nil) || len(a.DependencyFiles) > 0 && len(a.DeliveryFiles) == 0 || kind != "review" && a.RetryOf != "" {
		return ErrProjectActionSubmitInvalid
	}
	if (kind == "control_run") != (a.Control != nil) {
		return ErrProjectActionSubmitInvalid
	}
	if err := validateProjectExtra(kind, a); err != nil {
		return err
	}
	if a.OwnerDecision != nil && (kind != "record_acceptance" || a.RunID == "") {
		return ErrProjectActionSubmitInvalid
	}
	if kind != "record_acceptance" && a.Items != nil || kind != "complete_task" && a.Summary != "" || kind != "control_node" && a.Operation != "" || kind != "control_node" && kind != "request_repair" && (a.Instruction != "" || a.NodeRunID != "") {
		return ErrProjectActionSubmitInvalid
	}
	switch kind {
	case "record_acceptance":
		if d := a.OwnerDecision; d != nil {
			if err := d.validate(); err != nil {
				return err
			}
			if d.Outcome != "complete" {
				if len(a.Items) != 0 {
					return ErrProjectActionSubmitInvalid
				}
				a.Items = nil
				return nil
			}
		}
		normalized, err := normalizeProjectCompletionItems(a.Items)
		if err != nil {
			return err
		}
		a.Items = normalized
	case "complete_task":
		if strings.TrimSpace(a.Summary) == "" {
			return errors.New("project closeout: summary required")
		}
	case "control_node":
		if !slices.Contains(projectNodeOperations, a.Operation) || strings.TrimSpace(a.Instruction) == "" || len(a.Instruction) > 8000 || !projectNodeRunID(a.NodeRunID) {
			return ErrProjectActionSubmitInvalid
		}
	case "request_repair":
		if strings.TrimSpace(a.Instruction) == "" || strings.TrimSpace(a.NodeRunID) == "" {
			return ErrProjectActionSubmitInvalid
		}
	}
	return nil
}

// Recheck the Run and evidence both before asking and after approval. Bind
// completion to the reviewed acceptance list, and repair to the exact attempt.
func checkProjectCloseout(ctx context.Context, svc *Service, store *TaskStore, root, kind string, a projectCloseoutArgs) (Task, *Runflow, string, error) {
	fail := func(err error) (Task, *Runflow, string, error) { return Task{}, nil, "", err }
	task, err := store.GetTask(ctx, a.TaskID)
	if err != nil {
		return fail(err)
	}
	if task.RootID != root || task.ArchivedAt != "" {
		return fail(ErrProjectCutoverTargetMismatch)
	}
	run, err := projectBoundRun(ctx, store, task.ID)
	current := run != nil
	if err != nil {
		return fail(err)
	}
	if kind == "manage" {
		if a.Management == nil || runIDOf(run) != a.RunID {
			return fail(ErrProjectCutoverTargetMismatch)
		}
		stamp, err := managementStamp(ctx, svc, store, task, run, *a.Management)
		return task, run, stamp, err
	}
	direct := !current && run == nil && a.RunID == "" && directReviewScope(kind)
	if kind == "disposition" && run == nil && !current && a.RunID == "" {
		direct = true
	} else if direct && !(kind == "archive_task" && hasDispositionCancellation(ctx, store, task)) {
		if _, err := projectDirectExchange(ctx, store, task); err != nil {
			return fail(err)
		}
	} else if !direct && (!current || run == nil || run.ID != a.RunID || run.TaskID != task.ID) {
		return fail(errors.New("project closeout: run is not current for task"))
	}
	if kind == "archive_task" {
		if !isTerminalStatus(task.Status) {
			return fail(ErrTaskNotArchivable)
		}
		return task, run, string(task.Status), nil
	}
	if isTerminalStatus(task.Status) {
		return fail(ErrProjectActionSubmitRevoked)
	}
	if kind == "disposition" {
		stamp, err := checkProjectDisposition(ctx, svc, store, task, run, a.Disposition)
		return task, run, stamp, err
	}
	ctx, err = withVerifiedReviewMissing(ctx, svc, store, task, run, a.RepairSource)
	if err != nil {
		return fail(err)
	}
	if kind == "control_node" {
		row, stamp, err := projectControlTarget(ctx, store, run, a)
		if err == nil && (a.Operation == "send" || a.Operation == "resume") {
			err = preflightProjectRepairFact(context.WithValue(ctx, projectCorrectionOperationKey{}, a.Operation), store, run, row, a.RepairSource)
		}
		return task, run, stamp, err
	}
	stamp := ""
	if run != nil {
		stamp = fmt.Sprintf("%d", run.Revision)
	}
	if kind == "control_run" {
		stamp, err := projectRunControlStamp(ctx, store, task, run, a.Control, svc.ApprovalUser())
		return task, run, stamp, err
	}
	if kind == "schedule_check" || kind == "review" {
		extra, err := projectExtraStamp(ctx, svc, store, kind, task, run, a)
		return task, run, extra, err
	}
	if kind == "request_repair" {
		row, err := svc.preflightProjectRepair(ctx, root, task.ID, run.ID, a.NodeRunID, a.Instruction)
		if err != nil {
			return fail(err)
		}
		if err := preflightProjectRepairFact(ctx, store, run, row, a.RepairSource); err != nil {
			return fail(err)
		}
		if projectDependencyBlocked(row) {
			evidence, err := json.Marshal([]any{row.ID, row.BindingVersion, row.SessionKey, row.FinishedAt, row.Output})
			if err != nil {
				return fail(err)
			}
			stamp += ":" + projectPayloadHash(string(evidence))
		}
		return task, run, fmt.Sprintf("%s:%d:%s", stamp, row.ExecutionGen, row.Status), nil
	}
	review, err := svc.ProjectDeliveryReviewStatus(ctx, root, task.ID, a.RunID)
	if err != nil {
		return fail(err)
	}
	stamp, _, err = checkProjectAcceptance(ctx, svc, store, task, run, kind, a, review)
	if err != nil {
		return fail(err)
	}
	return task, run, stamp, nil
}
