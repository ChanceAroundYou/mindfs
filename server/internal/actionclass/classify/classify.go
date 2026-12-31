package classify

import "fmt"

// ActorRole 是受管身份的角色分类，供动作分类与各入口共用。
type ActorRole string

const (
	RoleOperator ActorRole = "operator"
	RoleChat     ActorRole = "chat"
	RoleRouter   ActorRole = "router"
	RoleWorker   ActorRole = "worker"
	RoleSchedule ActorRole = "schedule"
	RoleLocalCLI ActorRole = "local_cli"
)

// Project Router 1c 的统一动作分类。所有入口（agentgw 网关、API、CLI、MCP、
// Router 动作）都应复用这里的分类后果，而不是各自维护一份动作表。
//
// 分类只回答「这个动作是什么、属于哪一层、有什么 R02 后果」，不回答
// 「当前调用者能不能做」；授权判断在 authority.go / Matrix 中完成。

// Action 是跨入口共用的动作名。取值与 agentgw.ActionKind 的字符串一致，
// 使既有网关入口可以直接按名字映射，不产生第二套编号。
type Action string

const (
	ActionRead Action = "read"

	ActionSessionCreate Action = "session.create"
	ActionSessionSend   Action = "session.send"

	ActionSessionFork    Action = "session.fork"
	ActionSessionCompact Action = "session.compact"
	ActionSessionArchive Action = "session.archive"
	ActionSessionRepoint Action = "session.repoint"

	ActionProjectRouterStatus       Action = "project.router.status"
	ActionProjectRouterSelect       Action = "project.router.select"
	ActionProjectRouterCreate       Action = "project.router.create_task"
	ActionProjectRouterEditDocument Action = "project.router.edit_document"
	ActionProjectRouterRenewRead    Action = "project.router.renew_read"
	ActionProjectRouterRenewTask    Action = "project.router.renew_task"
	ActionProjectRouterTakeover     Action = "project.router.takeover_task"

	ActionTaskCreate      Action = "task.create"
	ActionTaskMessage     Action = "task.message"
	ActionTaskStart       Action = "task.start"
	ActionTaskMutation    Action = "task.mutation"
	ActionTaskArchive     Action = "task.archive"
	ActionTaskComplete    Action = "task.complete"
	ActionTaskCancel      Action = "task.cancel"
	ActionTaskReopen      Action = "task.reopen"
	ActionWorkflowCreate  Action = "workflow.create"
	ActionWorkflowPatch   Action = "workflow.patch_apply"
	ActionWorkflowPublish Action = "workflow.publish"
	ActionScheduleCreate  Action = "schedule.create"
	ActionScheduleUpdate  Action = "schedule.update"
	ActionScheduleRun     Action = "schedule.run"

	ActionTaskRetryNode     Action = "task.retry_node"
	ActionTaskSkipNode      Action = "task.skip_node"
	ActionTaskCancelNode    Action = "task.cancel_node"
	ActionTaskPatchRunGraph Action = "task.patch_run_graph"
	ActionTaskSpawn         Action = "task.spawn"

	ActionSessionDelete            Action = "session.delete"
	ActionTaskDelete               Action = "task.delete"
	ActionTaskTerminate            Action = "task.terminate"
	ActionWorkflowPublishGlobal    Action = "workflow.publish_global"
	ActionWorkflowPublishOverwrite Action = "workflow.publish_overwrite"
	ActionWorkflowDelete           Action = "workflow.delete"
	ActionScheduleDelete           Action = "schedule.delete"
)

// 1c 新增的动作名：普通接管与终态管理，以及 R02 七类边界中未被既有
// ActionKind 覆盖的动作。新入口必须使用这些共享名字，不能自造别名。
const (
	ActionTaskTakeover     Action = "task.takeover"
	ActionTaskRename       Action = "task.rename"
	ActionTaskUnarchive    Action = "task.unarchive"
	ActionTaskSummarize    Action = "task.summarize"
	ActionServiceStop      Action = "service.stop"
	ActionBillingSpend     Action = "billing.spend"
	ActionExternalPublish  Action = "external.publish"
	ActionProjectDirection Action = "project.direction.change"
	ActionSecretCreate     Action = "secret.create"
	ActionSecretRotate     Action = "secret.rotate"
	ActionPermissionModify Action = "permission.modify"

	ActionSessionMaintenanceRescue  Action = "session.maintenance.rescue"
	ActionSessionMaintenanceRestore Action = "session.maintenance.restore"
	ActionWorktreeTeardown          Action = "task.worktree.teardown"
	ActionCreateApproval            Action = "approval.create"
	ActionWorkflowSave              Action = "workflow.save"
)

// Layer 是治理层级。L3 与 R02 动作对非操作员角色都需要用户审批。
type Layer int

const (
	LayerRead Layer = iota
	LayerCollab
	LayerWrite
	LayerWorkerSchedule
	LayerHighRisk
)

func (l Layer) String() string {
	switch l {
	case LayerRead:
		return "L0"
	case LayerCollab:
		return "L1"
	case LayerWrite:
		return "L2"
	case LayerWorkerSchedule:
		return "L2-W"
	case LayerHighRisk:
		return "L3"
	default:
		return fmt.Sprintf("L%d", int(l))
	}
}

// R02Boundary 是 R02 必须事先询问用户的七类后果。
type R02Boundary string

const (
	R02DeleteData       R02Boundary = "delete_data"
	R02StopService      R02Boundary = "stop_service"
	R02Spend            R02Boundary = "spend"
	R02ExternalPublish  R02Boundary = "external_publish"
	R02ProductDirection R02Boundary = "product_direction"
	R02KeyManagement    R02Boundary = "key_management"
	R02ModifyPermission R02Boundary = "modify_permissions"
)

// R02Boundaries 返回 R02 七类边界（测试与文档共用的唯一清单）。
func R02Boundaries() []R02Boundary {
	return []R02Boundary{
		R02DeleteData, R02StopService, R02Spend, R02ExternalPublish,
		R02ProductDirection, R02KeyManagement, R02ModifyPermission,
	}
}

// ClassifyFlags 携带按目标现场变化的分类条件。
type ClassifyFlags struct {
	TargetRunning bool
	CrossNode     bool
}

// ActionClass 是一个动作的共享分类结果。
type ActionClass struct {
	Action Action
	Layer  Layer
	R02    []R02Boundary

	// ProjectScoped 表示动作必须携带经 controlsync 核对的稳定项目引用；
	// 引用只证明项目身份与修订，不是访问许可。
	ProjectScoped bool
	// ReadOnly 是只读动作。
	ReadOnly bool
	// Execution 表示动作会恢复或启动执行（终态下必须显式继续）。
	Execution bool
	// TerminalManage 表示终态任务仍允许的管理动作（R03）。
	TerminalManage bool
	// Audit 表示放行后仍需留审计记录（兼容既有 worker 审计）。
	Audit bool
}

// NeedsUserApproval 报告该角色执行此分类是否需要用户审批。
// operator 是已认证的用户本身；local_cli/schedule/未知角色不能代用户审批，
// 只能由网关上层按 fail-closed 处理。
func (c ActionClass) NeedsUserApproval(role ActorRole) bool {
	if role == RoleOperator {
		return false
	}
	if len(c.R02) > 0 || c.Layer == LayerHighRisk {
		return true
	}
	return false
}

var r02ByAction = map[Action][]R02Boundary{
	ActionTaskDelete:               {R02DeleteData},
	ActionSessionDelete:            {R02DeleteData},
	ActionWorkflowDelete:           {R02DeleteData},
	ActionScheduleDelete:           {R02DeleteData},
	ActionWorktreeTeardown:         {R02DeleteData},
	ActionSessionMaintenanceRescue: {},
	ActionServiceStop:              {R02StopService},
	ActionTaskTerminate:            {R02StopService},
	ActionBillingSpend:             {R02Spend},
	ActionExternalPublish:          {R02ExternalPublish},
	ActionProjectDirection:         {R02ProductDirection},
	ActionSecretCreate:             {R02KeyManagement},
	ActionSecretRotate:             {R02KeyManagement},
	ActionPermissionModify:         {R02ModifyPermission},
}

var projectScopedActions = map[Action]bool{
	ActionProjectRouterEditDocument: true,
	ActionTaskTakeover:              true,
	ActionProjectDirection:          true,
	ActionExternalPublish:           true,
	ActionPermissionModify:          true,
	ActionSecretCreate:              true,
	ActionSecretRotate:              true,
	ActionWorkflowPublish:           true,
	ActionWorkflowPublishGlobal:     true,
	ActionWorkflowPublishOverwrite:  true,
	ActionWorkflowSave:              true,
	ActionSessionMaintenanceRescue:  true,
	ActionSessionMaintenanceRestore: true,
	ActionWorktreeTeardown:          true,
}

var executionActions = map[Action]bool{
	ActionTaskStart:         true,
	ActionTaskReopen:        true,
	ActionTaskRetryNode:     true,
	ActionTaskSkipNode:      true,
	ActionTaskCancelNode:    true,
	ActionTaskPatchRunGraph: true,
	ActionTaskSpawn:         true,
	ActionScheduleRun:       true,
}

var terminalManageActions = map[Action]bool{
	ActionTaskArchive:   true,
	ActionTaskUnarchive: true,
	ActionTaskRename:    true,
	ActionTaskSummarize: true,
}

var knownActions = map[Action]bool{
	ActionRead:          true,
	ActionSessionCreate: true, ActionSessionSend: true,
	ActionSessionFork: true, ActionSessionCompact: true, ActionSessionArchive: true, ActionSessionRepoint: true,
	ActionProjectRouterStatus: true, ActionProjectRouterSelect: true, ActionProjectRouterCreate: true, ActionProjectRouterEditDocument: true, ActionProjectRouterRenewRead: true, ActionProjectRouterRenewTask: true, ActionProjectRouterTakeover: true,
	ActionTaskCreate: true, ActionTaskMessage: true, ActionTaskStart: true, ActionTaskMutation: true,
	ActionTaskArchive: true, ActionTaskComplete: true, ActionTaskCancel: true, ActionTaskReopen: true,
	ActionWorkflowCreate: true, ActionWorkflowPatch: true, ActionWorkflowPublish: true,
	ActionScheduleCreate: true, ActionScheduleUpdate: true, ActionScheduleRun: true,
	ActionTaskRetryNode: true, ActionTaskSkipNode: true, ActionTaskCancelNode: true,
	ActionTaskPatchRunGraph: true, ActionTaskSpawn: true,
	ActionSessionDelete: true, ActionTaskDelete: true, ActionTaskTerminate: true,
	ActionWorkflowPublishGlobal: true, ActionWorkflowPublishOverwrite: true, ActionWorkflowDelete: true,
	ActionScheduleDelete: true,
	ActionTaskTakeover:   true, ActionTaskRename: true, ActionTaskUnarchive: true, ActionTaskSummarize: true,
	ActionServiceStop: true, ActionBillingSpend: true, ActionExternalPublish: true,
	ActionProjectDirection: true, ActionSecretCreate: true, ActionSecretRotate: true, ActionPermissionModify: true,
	ActionSessionMaintenanceRescue: true, ActionSessionMaintenanceRestore: true,
	ActionWorktreeTeardown: true, ActionCreateApproval: true, ActionWorkflowSave: true,
}

// Classify 返回动作的共享分类。未知动作返回 ok=false，调用方必须 fail-closed。
func Classify(action Action, flags ClassifyFlags) (ActionClass, bool) {
	if !knownActions[action] {
		return ActionClass{}, false
	}
	class := ActionClass{Action: action, Layer: LayerWrite}
	switch action {
	case ActionRead, ActionProjectRouterStatus:
		class.Layer = LayerRead
		class.ReadOnly = true
	case ActionSessionCreate, ActionSessionSend:
		class.Layer = LayerCollab
	case ActionTaskCancel:
		if flags.TargetRunning || flags.CrossNode {
			class.Layer = LayerHighRisk
		}
	case ActionTaskRetryNode, ActionTaskSkipNode, ActionTaskCancelNode, ActionTaskPatchRunGraph, ActionTaskSpawn:
		class.Layer = LayerWorkerSchedule
	case ActionSessionDelete, ActionTaskDelete, ActionTaskTerminate,
		ActionWorkflowPublishGlobal, ActionWorkflowPublishOverwrite,
		ActionWorkflowDelete, ActionScheduleDelete,
		ActionServiceStop, ActionBillingSpend, ActionExternalPublish, ActionProjectDirection,
		ActionSecretCreate, ActionSecretRotate, ActionPermissionModify,
		ActionSessionMaintenanceRescue, ActionSessionMaintenanceRestore, ActionWorktreeTeardown:
		class.Layer = LayerHighRisk
	}
	if class.Layer == LayerWorkerSchedule {
		class.Audit = true
	}
	class.R02 = append(class.R02, r02ByAction[action]...)
	class.ProjectScoped = projectScopedActions[action]
	class.Execution = executionActions[action]
	class.TerminalManage = terminalManageActions[action]
	return class, true
}

// NeedsApproval 是给既有 agentgw 网关使用的便捷判断：指定层级的动作对
// 非操作员角色是否必须走审批。R02 动作即使不在 L3 也必须审批。
func NeedsApproval(action Action, flags ClassifyFlags, role ActorRole) (bool, bool) {
	class, ok := Classify(action, flags)
	if !ok {
		return false, false
	}
	if role == RoleOperator {
		return false, true
	}
	if len(class.R02) > 0 || class.Layer == LayerHighRisk {
		return true, true
	}
	return false, true
}
