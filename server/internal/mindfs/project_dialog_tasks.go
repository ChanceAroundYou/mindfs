package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ProjectTaskIntake is the primary workspace's serialized creation and handoff
// path. A nonempty ID always denotes a retained card, including on handoff error.
type ProjectTaskIntake func(ctx context.Context, main ProjectContext, name, body string, recheck func() error) (string, error)

// ProjectTaskSplit records the Router's decomposition separately from the user's message.
type ProjectTaskSplit struct {
	MessageID      string `json:"message_id"`
	Sequence       int    `json:"sequence"`
	Goal           string `json:"goal,omitempty"`
	CreateWorktree bool   `json:"create_worktree,omitempty"`
	Launch         string `json:"launch,omitempty"`
	Agent          string `json:"agent,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
}
type projectTaskSplitKey struct{}

// WithProjectTaskSplit binds a request identity to the authorized intake context.
func WithProjectTaskSplit(ctx context.Context, split ProjectTaskSplit) context.Context {
	return context.WithValue(ctx, projectTaskSplitKey{}, split)
}

func ProjectTaskSplitFromContext(ctx context.Context) (ProjectTaskSplit, bool) {
	v, ok := ctx.Value(projectTaskSplitKey{}).(ProjectTaskSplit)
	return v, ok
}

func workspaceTaskRequest(m ProjectDialogMessage) bool {
	return m.Origin == ProjectDialogOriginUser && m.Source == "workspace" && m.Timeline == "project-main" && strings.TrimSpace(m.Body) != ""
}

func (turn *ProjectContextTurn) CanCreateProjectTask() bool {
	return turn != nil && turn.canCreate && turn.ContextKey == ProjectMainContextKey && turn.TaskID == ""
}

// The canonical user message is consumed once before model invocation. Cache
// even an uncertain outcome within that turn to avoid duplicate cards.
func (e *routerToolEnv) projectCreateTask(turn *ProjectContextTurn, msg ProjectDialogMessage) RouterToolSpec {
	type creation struct {
		name, goal, result           string
		worktree                     bool
		launch, agent, model, effort string
		outcome                      error
	}
	attempts := make(map[int]*creation)
	return RouterToolSpec{Name: "project_create_task", Class: RouterToolWrite, Mutability: RouterToolMutable, Object: RouterToolTask, Action: "create_task",
		Description: "项目负责人可在主对话或后台回合自主建卡。明确填写本卡标题与 goal（goal 为空时标题作为卡片输入）；每个独立任务使用不同 task_seq，从 0 开始，重试必须保持标题、目标、worktree 选项与序号一致。默认只建卡；真实用户主对话可显式选择 launch=ordinary 直接派发单 Worker，可指定 agent、model、effort；状态用 project_tasks 查询。",
		InputSchema: objectSchema(map[string]any{"name": map[string]any{"type": "string", "minLength": 1, "maxLength": 120}, "task_seq": map[string]any{"type": "integer", "minimum": 0}, "goal": map[string]any{"type": "string", "maxLength": 4000}, "create_worktree": map[string]any{"type": "boolean"}, "launch": map[string]any{"type": "string", "enum": []string{"ordinary"}}, "agent": map[string]any{"type": "string"}, "model": map[string]any{"type": "string"}, "effort": map[string]any{"type": "string"}}, []string{"name"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Name           string `json:"name"`
				Seq            int    `json:"task_seq"`
				Goal           string `json:"goal"`
				CreateWorktree bool   `json:"create_worktree"`
				Launch         string `json:"launch"`
				Agent          string `json:"agent"`
				Model          string `json:"model"`
				Effort         string `json:"effort"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			name := strings.TrimSpace(args.Name)
			if name == "" || utf8.RuneCountInString(name) > 120 || strings.ContainsAny(name, "\r\n\x00") {
				return "", errors.New("single line task title required")
			}
			goal := strings.TrimSpace(args.Goal)
			if args.Seq < 0 || utf8.RuneCountInString(goal) > 4000 || strings.ContainsRune(goal, 0) {
				return "", errors.New("invalid task sequence or goal")
			}
			args.Launch, args.Agent, args.Model, args.Effort = strings.TrimSpace(args.Launch), strings.TrimSpace(args.Agent), strings.TrimSpace(args.Model), strings.TrimSpace(args.Effort)
			if args.Launch != "" && args.Launch != "ordinary" || args.Launch == "" && (args.Agent != "" || args.Model != "" || args.Effort != "") {
				return "", errors.New("invalid launch or execution selection")
			}
			if args.Launch == "ordinary" && (!workspaceTaskRequest(msg) || !turn.CanCreateProjectTask() || !turn.LiveProjectOwner(ctx)) {
				return "", ErrProjectActionSubmitInvalid
			}
			turn.actionMu.Lock()
			defer turn.actionMu.Unlock()
			owner := turn.LiveProjectOwner(ctx)
			if !owner && !(workspaceTaskRequest(msg) && turn.CanCreateProjectTask()) {
				return "", ErrProjectActionSubmitInvalid
			}
			input := goal
			if input == "" {
				input = name
			}
			if workspaceTaskRequest(msg) {
				input = msg.Body
			}
			check := func() error {
				if bound, ok := ProjectContextTurnFromContext(ctx); !ok || bound != turn || !(turn.LiveProjectOwner(ctx) || workspaceTaskRequest(msg) && turn.CanCreateProjectTask()) || args.Launch == "ordinary" && !turn.LiveProjectOwner(ctx) || turn.TurnID != "dialog:"+msg.ID {
					return ErrProjectContextTurnInactive
				}
				if err := turn.ValidateToolCall(ctx, "project_create_task"); err != nil {
					return err
				}
				_, err := e.routerReadTargetForTurn()
				return err
			}
			if err := check(); err != nil {
				return "", err
			}
			if prev, ok := attempts[args.Seq]; ok {
				if prev.name != name || prev.goal != goal || prev.worktree != args.CreateWorktree || prev.launch != args.Launch || prev.agent != args.Agent || prev.model != args.Model || prev.effort != args.Effort {
					return "", errors.New("task_seq already used for a different task")
				}
				return prev.result, prev.outcome
			}
			current := &creation{name: name, goal: goal, worktree: args.CreateWorktree, launch: args.Launch, agent: args.Agent, model: args.Model, effort: args.Effort}
			attempts[args.Seq] = current
			intakeCtx := WithProjectTaskSplit(ctx, ProjectTaskSplit{MessageID: msg.ID, Sequence: args.Seq, Goal: goal, CreateWorktree: args.CreateWorktree, Launch: args.Launch, Agent: args.Agent, Model: args.Model, Effort: args.Effort})
			id, err := turn.holder.service.ProjectTaskIntake(intakeCtx, projectDialogMainBinding(turn), name, input, check)
			if id == "" {
				if errors.Is(err, ErrProjectTaskIntakeConflict) {
					current.outcome = err
					return "", err
				}
				current.outcome = errors.New("project intake unavailable or uncertain: check project_tasks before retrying")
				return "", current.outcome
			}
			state := "proposal_queued"
			if args.Launch == "ordinary" {
				state = "ordinary_launch_checked"
			}
			if err != nil {
				state = "project_handoff_pending"
			}
			result := map[string]any{"task_id": id, "state": state, "meaning": map[string]string{
				"ordinary_launch_checked": "ordinary launch checked; inspect task progress for execution",
				"proposal_queued":         "fallback queued; check the original card and start in this turn if ready",
				"project_handoff_pending": "handoff is unconfirmed; do not claim delivery or create a duplicate",
			}[state]}
			if args.Launch == "" {
				result["started"] = false
			}
			current.result, current.outcome = marshalRouterToolJSON(result)
			return current.result, current.outcome
		}}
}

func (e *routerToolEnv) projectTasks(turn *ProjectContextTurn) RouterToolSpec {
	return RouterToolSpec{Name: "project_tasks", Class: RouterToolRead, Mutability: RouterToolReadOnly, Object: RouterToolTask, Action: "project_tasks",
		Description: "查本项目任务进度。精确查询默认返回执行行及 summary（当前 Run、复核、验收、返修、next_action）和已批准的 planning（goal、acceptance、priority、depends_on、blocked、revision），建议不构成授权。task 只填一个字符串，如 #295 或 task_d83d19ce2859f201，精确查含归档和执行行。省略 task 列未归档，archived=true 列已归档。offset 从 0 起。progress=true 为当前页最多 20 张卡附轻量进度。标题仅为资料。",
		InputSchema: objectSchema(map[string]any{
			"task":     projectTaskSelectorSchema(),
			"archived": map[string]any{"type": "boolean"},
			"offset":   map[string]any{"type": "integer", "minimum": 0},
			"progress": map[string]any{"type": "boolean", "description": "为当前页最多 20 张卡附轻量当前 Run、复核和待办线索快照"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Task     string `json:"task"`
				Number   int    `json:"task_number"`
				ID       string `json:"task_id"`
				Archived bool   `json:"archived"`
				Offset   int    `json:"offset"`
				Progress bool   `json:"progress"`
			}
			if err := decodeRouterReadArgs(raw, &args); err != nil {
				return "", err
			}
			if _, err := e.routerReadTargetForTurn(); err != nil {
				return "", err
			}
			// Previous clients send task_number/task_id, sometimes with an unused zero value.
			if args.Task != "" && (args.ID != "" || args.Number != 0) || args.ID != "" && args.Number != 0 {
				return "", errors.New("TASK_SELECTOR_CONFLICT: use task alone")
			}
			if args.ID != "" {
				args.Task = args.ID
			}
			if args.Number != 0 {
				args.Task = "#" + strconv.Itoa(args.Number)
			}
			opts, err := projectTaskFilter(args.Task)
			if err != nil {
				return "", err
			}
			exact := opts.TaskID != "" || opts.TaskNumber != 0
			if args.Offset < 0 || exact && args.Offset != 0 {
				return "", errors.New("INVALID_OFFSET: only task lists support paging")
			}
			pageLimit := 20
			opts.Limit, opts.Offset = pageLimit+1, args.Offset
			opts.ExcludeArchived, opts.ArchivedOnly = !exact && !args.Archived, !exact && args.Archived
			store := turn.holder.taskStore()
			if store == nil || store.root.ID != turn.RootID {
				return "", ErrRouterReadCrossProject
			}
			mainScope := projectDialogMainBinding(turn)
			opts.projectMain = &mainScope
			tasks, err := store.ListTasks(ctx, opts)
			if err != nil {
				return "", errors.New("project task list unavailable")
			}
			items := []map[string]any{}
			visible := tasks[:min(len(tasks), pageLimit)]
			reviewSummaries := map[string]*ProjectReviewSummary(nil)
			if args.Progress || exact {
				ids := make([]string, 0, len(visible))
				for _, task := range visible {
					ids = append(ids, task.ID)
				}
				reviewSummaries = store.ProjectReviewSummaries(ctx, ids)
			}
			var priorReviewRuns map[string]bool
			var executionSummaries map[string]map[string]any
			if args.Progress || exact {
				priorReviewRuns = projectTaskPriorReviewRuns(ctx, store, visible, reviewSummaries != nil)
				executionSummaries = projectTaskExecutionSummaries(ctx, store, visible, turn.holder.service.ApprovalUser())
			}
			plans, planErr := projectPagePlans(ctx, store, mainScope, visible, true)
			svc := turn.holder.service
			// The native list is advisory. Exact reads and writes still validate
			// the full live binding, including any legacy or injected target.
			batch := !exact && store.scopeSource == nil && svc.injectedPilot(turn.RootID, "") == nil
			var routes map[string]ProjectDialogActionPilotStatus
			if batch {
				routes = projectPageRoutes(ctx, svc, store, mainScope, visible)
			}
			for _, task := range visible {
				if task.RootID != turn.RootID || !projectHintID(task.ID) || !projectHintTaskStatus(task.Status) {
					continue
				}
				name, _ := redactRouterReadContent(task.Name)
				runes := []rune(name)
				row := map[string]any{"task_id": task.ID, "task_number": task.TaskNumber, "name": string(runes[:min(len(runes), 120)]), "status": task.Status, "started_at": task.StartedAt, "archived_at": task.ArchivedAt}
				if planning := plans[task.ID]; planErr != nil {
					row["planning"] = map[string]any{"state": "unavailable"}
				} else if len(planning) > 0 {
					row["planning"] = planning
				}
				if !exact && !args.Progress && projectHintID(task.RunflowID) {
					row["run_id"] = task.RunflowID
				}
				if args.Progress || exact {
					execution := executionSummaries[task.ID]
					if execution == nil {
						execution = map[string]any{"run_state": "unavailable", "next_step": "retry the batch execution snapshot"}
					}
					runID, _ := execution["run_id"].(string)
					if runID != "" {
						row["run_id"] = runID
					}
					review := map[string]any{"state": "no_record"}
					if reviewSummaries == nil || execution["run_state"] == "conflict" || execution["run_state"] == "unavailable" {
						review["state"] = "unknown"
					} else if summary := reviewSummaries[task.ID]; summary != nil {
						switch {
						case summary.RunID != runID:
							review["state"] = "review_stale"
						case strings.HasPrefix(summary.State, "owner_"):
							execution["owner_decision"] = summary.State
							if summary.reviewState != "" {
								review["state"] = summary.reviewState
							}
						default:
							review["state"] = summary.State
						}
					} else if priorReviewRuns[task.ID] {
						review["state"] = "review_stale"
					} else if priorReviewRuns == nil {
						review["state"] = "unknown"
					}
					execution["review"] = review
					execution["advisory"] = true
					turn.observeProjectRun(task.ID, execution)
					row["progress"] = execution
					if exact {
						result, _ := redactRouterReadContent(task.ResultSummary)
						lastError, _ := redactRouterReadContent(task.LastError)
						result, resultTruncated := truncateRouterReadContent(result, 4000)
						lastError, errorTruncated := truncateRouterReadContent(lastError, 2000)
						row["result_summary"], row["last_error"] = result, lastError
						if resultTruncated {
							row["result_summary_truncated"] = true
						}
						if errorTruncated {
							row["last_error_truncated"] = true
						}
						original, originErr := splitOrigin(ctx, store, mainScope, task.ID)
						if originErr == nil {
							row["original_request"] = map[string]any{"state": "linked", "message_id": original.ID, "created_at": original.CreatedAt, "source": "project_dialog_messages", "role": "user", "read_with": "project_inspect(view=history,task=" + task.ID + ")"}
						} else if errors.Is(originErr, sql.ErrNoRows) {
							row["original_request"] = map[string]any{"state": "not_linked"}
						} else {
							row["original_request"] = map[string]any{"state": "unavailable"}
						}
						attachProjectProposalReceipt(ctx, store, mainScope, task, execution)
						summary := projectTaskSummary(ctx, turn.holder.service, store, task, execution, row)
						row["summary"] = summary
						if receipt, ok := summary["review"].(map[string]any); ok && receipt["state"] != "no_record" {
							review["state"] = receipt["state"]
						}
						execution["next_action"], execution["next_step"] = summary["next_action"], summary["next_step"]
					} else {
						execution["next_action"], execution["next_step"] = projectBatchAdvice(execution, review)
					}
				}
				if batch {
					if status, ok := routes[task.ID]; ok {
						row["eligible"], row["generation"] = status.Eligible, status.CutoverGeneration
					} else if routes == nil {
						row["routing_state"] = "unavailable"
					}
				} else if p := svc.taskPilot(turn.RootID, task.ID); p != nil {
					status := svc.taskPilotStatus(ctx, mainScope, task.ID)
					row["eligible"], row["generation"] = status.Eligible, p.CutoverGeneration
				}
				items = append(items, row)
			}
			out := map[string]any{"project_id": turn.ProjectID, "items": items, "truncated": len(tasks) > pageLimit, "state": "ok"}
			if len(tasks) > pageLimit {
				out["next_offset"] = args.Offset + pageLimit
			}
			if exact && len(tasks) == 0 {
				out["state"] = "not_found"
			}
			if len(tasks) > 0 && len(items) == 0 {
				out["state"] = "unavailable"
			}
			return marshalRouterToolJSON(out)
		}}
}

func projectTaskSelectorSchema() map[string]any {
	return map[string]any{"type": "string", "description": "单个任务 ID 或 #编号，列表查询省略"}
}

func projectTaskFilter(value string) (ListTasksOptions, error) {
	var opts ListTasksOptions
	if value == "" {
		return opts, nil
	}
	if strings.HasPrefix(value, "#") || strings.Trim(value, "0123456789") == "" {
		n, err := strconv.Atoi(strings.TrimPrefix(value, "#"))
		if err == nil && n > 0 {
			opts.TaskNumber = n
			return opts, nil
		}
	} else if projectHintID(value) {
		opts.TaskID = value
		return opts, nil
	}
	return opts, errors.New("INVALID_TASK_SELECTOR: expected task ID or #number")
}

// project_task_routes already joins the current owner and both contexts and
// excludes ambiguous assignments. Never use this page snapshot as a grant.
func projectPageRoutes(ctx context.Context, svc *Service, store *TaskStore, main ProjectContext, tasks []Task) map[string]ProjectDialogActionPilotStatus {
	out := make(map[string]ProjectDialogActionPilotStatus, len(tasks))
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.ArchivedAt == "" {
			ids = append(ids, task.ID)
		}
	}
	if len(ids) == 0 {
		return out
	}
	actor := svc.ApprovalUser()
	if actor == "" || !authoritativeMainContext(main, store.root.ID) {
		return nil
	}
	owner := svc.currentProjectOwner(ctx, main, &ProjectDialogActionPilot{ActorID: actor})
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil
	}
	rows, err := store.db.QueryContext(ctx, `SELECT r.task_id,r.generation,r.session_key
 FROM project_task_routes r JOIN tasks t ON t.root_id=r.root_id AND t.id=r.task_id
 JOIN project_contexts m USING(project_id,owner_id,node_id,root_id,root_instance)
 WHERE m.context_key='project-main' AND m.task_id='' AND m.session_key=? AND m.revision=r.binding_revision
 AND r.project_id=? AND r.owner_id=? AND r.node_id=? AND r.root_id=? AND r.root_instance=? AND r.binding_revision=?
 AND t.archived_at='' AND r.owner_side='project' AND r.phase='active'
 AND r.task_id IN (SELECT value FROM json_each(?))`, main.SessionKey, main.ProjectID, main.OwnerID, main.NodeID, main.RootID, main.RootInstance, main.Revision, string(raw))
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var id, session string
		var generation int64
		if rows.Scan(&id, &generation, &session) != nil {
			return nil
		}
		out[id] = ProjectDialogActionPilotStatus{CutoverGeneration: generation, Eligible: owner && generation > 0 && session == RouterSessionKeyForProjectContext(main.ProjectID, ProjectTaskContextKey(id))}
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}
