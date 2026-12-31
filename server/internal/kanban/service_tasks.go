package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (s *Service) CreateTask(ctx context.Context, in CreateTaskInput) (TaskDetail, error) {
	return s.createTask(ctx, in, false, nil)
}

// CreateProjectTask stores the original input in the creation event. Immediate
// requests are submitted to project-main; deferred requests retain an editable
// queued message for delivery after the user starts the task.
func (s *Service) CreateProjectTask(ctx context.Context, in CreateTaskInput) (TaskDetail, error) {
	return s.createTask(ctx, in, true, nil)
}

// The main context is supplied by the authenticated server, never decoded from task JSON.
type boundProjectMainKey struct{}

func (s *Service) CreateBoundProjectTask(ctx context.Context, in CreateTaskInput, main ProjectContext) (TaskDetail, error) {
	return s.CreateProjectTask(context.WithValue(ctx, boundProjectMainKey{}, main), in)
}
func (s *Service) CreateBoundProjectTaskOnce(ctx context.Context, in CreateTaskInput, main ProjectContext) (TaskDetail, bool, bool, error) {
	ctx = context.WithValue(ctx, boundProjectMainKey{}, main)
	if split, ok := ProjectTaskSplitFromContext(ctx); ok && split.Launch == "ordinary" {
		// The live owner must authorize the launch after creation. Startup must
		// never turn a retained but unapproved intake into a fresh dispatch.
		deferred := false
		in.StartImmediately = &deferred
		ctx = context.WithValue(ctx, ordinaryCreateKey{}, in)
	}
	return s.CreateProjectTaskOnce(ctx, in)
}

type projectIntakeResult struct{ replay, complete bool }

func (s *Service) CreateProjectTaskOnce(ctx context.Context, in CreateTaskInput) (TaskDetail, bool, bool, error) {
	split, ok := ProjectTaskSplitFromContext(ctx)
	if !ok || strings.TrimSpace(split.MessageID) == "" || split.Sequence < 0 {
		return TaskDetail{}, false, false, errors.New("project intake identity required")
	}
	result := &projectIntakeResult{}
	detail, err := s.createTask(ctx, in, true, result)
	return detail, result.replay, result.complete, err
}

func (s *Service) CompleteProjectTaskIntake(ctx context.Context, rootID, taskID string) error {
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	result, err := store.db.ExecContext(ctx, `UPDATE project_task_intakes SET completed=1 WHERE root_id=? AND task_id=?`, rootID, taskID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("project intake completion unavailable")
	}
	return nil
}

func (s *Service) createTask(ctx context.Context, in CreateTaskInput, project bool, intakeResult *projectIntakeResult) (TaskDetail, error) {
	rootID := strings.TrimSpace(in.RootID)
	if rootID == "" {
		return TaskDetail{}, errors.New("root_id required")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return TaskDetail{}, err
	}
	_, ordinary := ctx.Value(ordinaryCreateKey{}).(CreateTaskInput)
	var main *ProjectContext
	if bound, ok := ctx.Value(boundProjectMainKey{}).(ProjectContext); ok {
		if !project || bound.RootID != rootID || bound.ContextKey != ProjectMainContextKey || bound.TaskID != "" || bound.ProjectID != bound.Ref.ProjectID || bound.RootID != bound.Ref.RootID || bound.NodeID != bound.Ref.NodeID || bound.RootInstance != bound.Ref.RootInstance || bound.Revision != bound.Ref.Revision || bound.OwnerID == "" {
			return TaskDetail{}, errors.New("invalid project main context")
		}
		if err := ensureProjectContextSchema(ctx, store.db); err != nil {
			return TaskDetail{}, err
		}
		main = &bound
	}
	name := strings.TrimSpace(in.Name)
	input := strings.TrimSpace(in.Input)
	now := time.Now().UTC()
	branchMode, branch := normalizeTaskWorktreeBranch(in.WorktreeBranchMode, in.WorktreeBranch)
	taskID := newID("task")
	task := Task{
		ID:                 taskID,
		RootID:             rootID,
		Name:               name,
		CreateWorktree:     in.CreateWorktree,
		WorktreeBranchMode: branchMode,
		WorktreeBranch:     branch,
		Status:             StatusPending,
		Labels:             []string{},
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	projectQueue := project && input != "" && (ordinary || in.StartImmediately != nil && !*in.StartImmediately || in.ProjectQueueRequired())
	initialMessageID := ""
	if projectQueue {
		initialMessageID = "project-initial-" + taskID
	}
	payload := map[string]any{"input": input, "project_intake": project, "ordinary_intake": ordinary}
	if ordinary && main != nil {
		payload["ordinary_binding"] = main
	}
	if project {
		// Preserve the exact request and structured dispatch choices for recovery.
		payload["input"] = in.Input
		if split, ok := ProjectTaskSplitFromContext(ctx); ok {
			payload["project_split"] = split
		}
		payload["dispatch_intent"] = map[string]any{
			"start_immediately": in.StartImmediately, "workflow_choice": in.WorkflowChoice, "initial_message_id": initialMessageID,
			"workflow_version_id": in.WorkflowVersionID, "workflow_snapshot": in.ProjectWorkflowSnapshot, "agent": in.Agent, "model": in.Model,
			"effort": in.Effort, "fast_service": in.FastService, "mode": in.Mode,
		}
	}
	event := TaskEvent{ID: newID("event"), TaskID: taskID, Type: "task_created", Payload: eventPayload(payload), CreatedAt: now}
	var created Task
	if intakeResult != nil {
		split, _ := ProjectTaskSplitFromContext(ctx)
		identity := newProjectIntakeIdentity(rootID, split, name, in.Input)
		if in.CreateWorktree {
			identity.payload = projectIntakeDigest([]string{"worktree", identity.payload})
		}
		if err := store.ensureProjectIntakeSchema(ctx); err != nil {
			return TaskDetail{}, err
		}
		created, intakeResult.replay, intakeResult.complete, err = store.createTaskTracked(ctx, task, in.Wake, event, &identity, main)
		if err == nil && intakeResult.replay && (intakeResult.complete || main == nil) {
			return s.GetTask(ctx, rootID, created.ID)
		}
	} else {
		created, _, _, err = store.createTaskTracked(ctx, task, in.Wake, event, nil, main)
	}
	if err != nil {
		return TaskDetail{}, err
	}
	// 用落库后的行继续：任务号是 CreateTask 里分配的，建树命名（task-<编号>）依赖它。
	task = created
	taskID = created.ID
	if projectQueue {
		initialMessageID = "project-initial-" + taskID
	}
	// 先准备工作树。普通和项目任务已保存原始指令，失败时保留原卡供核对。
	if task.CreateWorktree {
		ensured, werr := s.ensureTaskWorktree(ctx, store, task)
		if werr != nil {
			if main != nil || ordinary {
				detail, _ := store.GetDetail(ctx, taskID)
				return detail, fmt.Errorf("create task worktree: %w", werr)
			}
			_ = store.DeleteTask(ctx, taskID)
			return TaskDetail{}, fmt.Errorf("create task worktree: %w", werr)
		}
		task = ensured
	}
	// 普通任务已与首条留言一并提交。其余入口沿用原有讨论或规划路径。
	if !ordinary && input != "" && (!project || projectQueue) {
		activitySvc, actErr := s.ActivityServiceForRoot(rootID)
		if actErr == nil {
			var choice string
			var versionID *string
			choice, versionID, actErr = normalizeCreateTaskWorkflow(in.WorkflowChoice, in.WorkflowVersionID)
			if actErr == nil {
				_, _, actErr = activitySvc.PostTaskMessage(ctx, TaskMessageInput{
					RootID:                  rootID,
					TaskID:                  taskID,
					Body:                    in.Input,
					WorkflowChoice:          choice,
					WorkflowVersionID:       versionID,
					ProjectWorkflowSnapshot: in.ProjectWorkflowSnapshot,
					ProjectInitialMessageID: initialMessageID,
					Agent:                   in.Agent,
					Model:                   in.Model,
					Effort:                  in.Effort,
					FastService:             in.FastService,
					AgentMode:               in.Mode,
					Defer:                   project || in.StartImmediately != nil && !*in.StartImmediately,
				})
			}
		}
		// 已持久入队的首条指令不能因 Router 暂不可用而回滚任务。
		if actErr != nil && !errors.Is(actErr, ErrRouterUnavailable) {
			if main == nil && !ordinary {
				_ = store.DeleteTask(ctx, taskID)
			}
			if main != nil {
				detail, _ := store.GetDetail(ctx, taskID)
				return detail, actErr
			}
			return TaskDetail{}, actErr
		}
	}
	return store.GetDetail(ctx, taskID)
}

// ResolveProjectSelectedWorkflow pins a selector reference to the version the
// user chose before the task can be handed to project dispatch.
func (s *Service) ResolveProjectSelectedWorkflow(ctx context.Context, rootID, ref string) (WorkflowVersion, error) {
	activity, err := s.ActivityServiceForRoot(rootID)
	if err != nil {
		return WorkflowVersion{}, err
	}
	v, err := activity.resolveWorkflowVersion(ctx, "", CommentWorkflowChoiceSpecified, &ref)
	if err != nil {
		return WorkflowVersion{}, err
	}
	return v, nil
}

// normalizeCreateTaskWorkflow 规整建任务时带的工作流选择。
//
// 空串按 `empty` 处理；版本只在 specified 时下发。
// 非法选择不在这里吞掉 —— 交给 ActivityService 的 normalizeWorkflowChoice 报错，
// 让用户在建卡这一步就看见问题，而不是任务建好、留言却派发失败。
//
// specified 但没版本在这里就拒：排队路径要等用户点「立即执行」才派发，如果放到
// 派发时才失败，卡片会一直停在待开始、每次点都报同一句错，用户无从修起。
func normalizeCreateTaskWorkflow(choice, versionID string) (string, *string, error) {
	normalized := strings.TrimSpace(choice)
	if normalized == "" {
		normalized = CommentWorkflowChoiceEmpty
	}
	if normalized != CommentWorkflowChoiceSpecified {
		return normalized, nil, nil
	}
	version := strings.TrimSpace(versionID)
	if version == "" {
		return normalized, nil, errors.New("workflow_version_id required when workflow_choice=specified")
	}
	return normalized, &version, nil
}

func (s *Service) ListTasks(ctx context.Context, rootID string, opts ListTasksOptions) ([]Task, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	return store.ListTasks(ctx, opts)
}

func (s *Service) ListTaskDetails(ctx context.Context, rootID string, opts ListTasksOptions) ([]TaskDetail, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	return store.ListTaskDetails(ctx, opts)
}

// TaskOverviewItem 是跨项目工作台的一行：任务 + 所属项目。
type TaskOverviewItem struct {
	RootID   string `json:"root_id"`
	RootName string `json:"root_name"`
	Task     Task   `json:"task"`
}

// Overview 汇总所有项目的在途任务（未终态 + 最近完成的少量，供工作台查看）。
// 始终排除已归档任务；只读，不建 store 之外的缓存；单个项目失败时跳过不阻塞全貌。
func (s *Service) Overview(ctx context.Context) ([]TaskOverviewItem, error) {
	if s == nil || s.Roots == nil {
		return nil, errors.New("root provider not configured")
	}
	items := []TaskOverviewItem{}
	for _, root := range s.Roots.ListRoots() {
		store, err := s.taskStore(root.ID)
		if err != nil {
			continue
		}
		tasks, err := store.ListTasks(ctx, ListTasksOptions{Limit: 50, ExcludeArchived: true})
		if err != nil {
			continue
		}
		for _, task := range tasks {
			items = append(items, TaskOverviewItem{RootID: root.ID, RootName: root.EffectiveName(), Task: task})
		}
	}
	return items, nil
}

func (s *Service) GetTask(ctx context.Context, rootID, taskID string) (TaskDetail, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return TaskDetail{}, err
	}
	return store.GetDetail(ctx, taskID)
}

// taskSessionNameSeparator 是任务名与 #编号之间的分隔，与后缀一起构成会话名。
const taskSessionNameSeparator = " / "

// ProjectQueueRequired keeps explicit execution choices in a durable instruction.
func (in CreateTaskInput) ProjectQueueRequired() bool {
	return in.WorkflowChoice == CommentWorkflowChoiceSpecified || in.WorkflowChoice == CommentWorkflowChoiceDisabled || in.Agent != "" || in.Model != "" || in.Effort != "" || in.Mode != "" || in.FastService != ""
}
