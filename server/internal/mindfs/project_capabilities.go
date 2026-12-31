package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

type projectCapability struct {
	Name           string         `json:"name"`
	Registered     bool           `json:"registered"`
	Bound          bool           `json:"bound"`
	Available      bool           `json:"available"`
	Reason         string         `json:"reason,omitempty"`
	Approval       bool           `json:"approval_required,omitempty"`
	ApprovalPolicy string         `json:"approval_policy,omitempty"`
	Schema         map[string]any `json:"schema,omitempty"`
}

// Snapshot project functions after pilot and closeout injection; retired tools are omitted.
func attachProjectCapabilities(in *ProjectContextRunInput, turn *ProjectContextTurn, cfg RouterConfig) {
	if in.dialog == nil || in.observationCheck == nil || turn.ContextKey != ProjectMainContextKey {
		return
	}
	tools, unavailable := availableProjectTools(in.Tools)
	in.Tools = tools
	specs := map[string]RouterToolSpec{}
	for _, tool := range in.Tools {
		specs[tool.Name] = tool
	}
	if _, ok := specs["project_inspect"]; !ok && len(unavailable) == 0 {
		return
	}
	tool := RouterToolSpec{Name: "router_capabilities", Object: RouterToolTask, Action: "capabilities", Class: RouterToolRead, Mutability: RouterToolReadOnly,
		Description: "查当前能力、不可用原因、接管状态和请求配置。指定 task 查在管任务（含刚建的卡），省略时汇总可用目标；指定 name 查单个工具及输入结构。可调用不表示动作已获批准。",
		InputSchema: objectSchema(map[string]any{"name": map[string]any{"type": "string"}, "task": map[string]any{"type": "string"}}, nil)}
	tool.Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
		var args struct {
			Name string `json:"name"`
			Task string `json:"task"`
		}
		if err := decodeRouterReadArgs(raw, &args); err != nil {
			return "", err
		}
		if bound, ok := ProjectContextTurnFromContext(ctx); !ok || bound != turn {
			return "", ErrProjectContextTurnInactive
		}
		if err := turn.ValidateToolCall(ctx, "router_capabilities"); err != nil {
			return "", err
		}
		svc := turn.holder.service
		// Use the grant captured by this turn, including revocation and expiry.
		if _, err := in.observationCheck(); err != nil {
			return "", err
		}
		writeErr := turn.ValidateToolCall(ctx, "project_create_task")
		if writeErr != nil && !errors.Is(writeErr, ErrProjectContextAuthVersionStale) {
			return "", writeErr
		}
		var targets map[string]*ProjectDialogActionPilot
		if args.Task != "" {
			id, err := resolveProjectSelector(ctx, turn.holder.taskStore(), turn, args.Task)
			if err != nil {
				return "", err
			}
			args.Task = id
			targets = map[string]*ProjectDialogActionPilot{}
			if target := turn.projectTarget(ctx, id); target != nil {
				targets[id] = target
			}
		} else {
			targets = turn.projectTargets(ctx)
		}
		unboundTarget := args.Task != "" && targets[args.Task] == nil
		type targetStatus struct {
			TaskID         string `json:"task_id"`
			Eligible       bool   `json:"eligible"`
			Available      bool   `json:"available"`
			Generation     int64  `json:"generation"`
			ApprovalPolicy string `json:"approval_policy"`
		}
		ids := make([]string, 0, len(targets))
		for id := range targets {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		statuses := make([]targetStatus, 0, len(ids))
		status := ProjectDialogActionPilotStatus{TaskID: args.Task}
		var taskAvailable bool
		var anyEligible, anyAvailable, anyUserApprovalRequired, anyOwner bool
		for _, id := range ids {
			s := svc.taskPilotStatus(ctx, projectDialogMainBinding(turn), id)
			// A replacement grant is not part of this turn's authority.
			eligible := s.Eligible && svc.taskPilot(turn.RootID, id) == targets[id]
			available := writeErr == nil && eligible && turn.hasApprovalFor(ctx, targets[id])
			policy := "unavailable"
			if eligible {
				policy = "requires_user_approval"
				if svc.projectOwnerRevision(ctx, projectDialogMainBinding(turn), targets[id]) < 0 {
					policy = "owner_policy"
				}
			}
			statuses = append(statuses, targetStatus{id, eligible, available, s.CutoverGeneration, policy})
			if args.Task == "" || args.Task == id {
				anyOwner = anyOwner || available && durableDispositionTarget(targets[id])
				anyEligible = anyEligible || eligible
				anyAvailable = anyAvailable || available
				anyUserApprovalRequired = anyUserApprovalRequired || (eligible && policy == "requires_user_approval")
			}
			if args.Task != "" && id == args.Task {
				status = s
				status.TaskID, status.Eligible = id, eligible
				taskAvailable = available
			}
		}
		if args.Task == "" {
			taskAvailable = anyAvailable
		}
		rows := map[string]projectCapability{}
		for key, t := range specs {
			row := projectCapability{Name: key, Registered: true, Bound: t.Handler != nil, Available: t.Handler != nil}
			if key == args.Name {
				row.Schema = t.InputSchema
			}
			rows[key] = row
		}
		reason := ""
		if !turn.CanCreateProjectTask() {
			reason = "task_intake_unavailable"
		}
		describe := func(key, reason string, approval bool) {
			row := rows[key]
			row.Name, row.Registered, row.Approval = key, true, approval
			if reason == "" && !row.Bound {
				reason = "not_bound_this_turn"
			}
			row.Available, row.Reason = row.Bound && reason == "", reason
			rows[key] = row
		}
		describe("project_create_task", reason, false)
		if cfg.Agent != "codex" && cfg.Agent != "claude" {
			describe("router_view_image", "adapter_image_result_unsupported", false)
		}
		reason = ""
		switch {
		case unboundTarget && turn.liveProjectTargets:
			reason = "task_unavailable"
		case unboundTarget:
			reason = "not_bound_this_turn"
		case len(targets) == 0:
			reason = "task_required"
		case !anyEligible:
			reason = "task_unavailable"
		case turn.dialogPilot == nil && !turn.liveProjectTargets:
			reason = "not_bound_this_turn"
		case !anyAvailable:
			reason = "approval_channel_missing"
		}
		workerReason := reason
		if anyEligible && !unboundTarget {
			workerReason = ""
			if svc.routerTranscriptReader() == nil {
				workerReason = "transcript_port_missing"
			}
		}
		describe("router_read_node_session", workerReason, false)
		for _, name := range []string{projectActionToolName, "project_manage", "project_disposition", "project_record_acceptance", "project_request_repair", "project_control_node", "project_review", "project_schedule_check", "project_control_run", "project_complete_task", "project_archive_task"} {
			if name == "project_disposition" {
				why := reason
				if why == "" && !anyOwner {
					why = "durable_project_owner_required"
				}
				describe(name, why, false)
			} else {
				describe(name, reason, anyUserApprovalRequired)
			}
			row := rows[name]
			row.ApprovalPolicy = "owner_routine_auto; high_risk_requires_approval"
			if name == "project_disposition" {
				row.ApprovalPolicy = "owner_risk_and_external_evidence_auto; idle_force_close_auto; superseded_and_terminated_require_approval"
			}
			if name == "project_manage" {
				row.Approval = true
				row.ApprovalPolicy = "management_proposals_require_user_approval; resource_decisions_by_owner; batch_write_per_item; reconcile_action_checks_existing_receipt_only"
			}
			if name == "project_review" {
				row.ApprovalPolicy += "; direct_reply_requires_approval"
			}
			rows[name] = row
		}
		if writeErr != nil {
			for name, spec := range specs {
				if spec.Class == RouterToolWrite || spec.Mutability == RouterToolMutable {
					row := rows[name]
					row.Available, row.Reason = false, "decision_version_changed"
					rows[name] = row
				}
			}
		}
		for name, why := range unavailable {
			read, write := agenttypes.ProjectToolClass(name)
			if read || write {
				rows[name] = projectCapability{Name: name, Registered: true, Reason: why}
			}
		}
		result := []projectCapability{}
		for _, row := range rows {
			if args.Name == "" || row.Name == args.Name {
				result = append(result, row)
			}
		}
		sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
		next := svc.ProjectRouterConfig(turn.Ref).Normalized()
		response := map[string]any{"context": turn.ContextKey, "project_id": turn.ProjectID, "root_id": turn.RootID, "turn_id": turn.TurnID, "revision": turn.Ref.Revision,
			"turn_request":       RouterSelection{Agent: cfg.Agent, Model: cfg.Model, Effort: cfg.Effort},
			"next_config":        RouterSelection{Agent: next.Agent, Model: next.Model, Effort: next.Effort},
			"available_for_task": taskAvailable, "targets": statuses, "tools": result,
			"scope": "project ownership, approval and current task state are checked at invocation", "as_of": time.Now().UTC()}
		if args.Task != "" {
			response["task_id"], response["generation"] = status.TaskID, status.CutoverGeneration
		}
		return marshalRouterToolJSON(response)
	}
	specs[tool.Name] = tool
	in.Tools = append(in.Tools, tool)
}
