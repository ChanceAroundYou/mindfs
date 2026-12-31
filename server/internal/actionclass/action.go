package actionclass

import "mindfs/server/internal/actionclass/classify"

// 共享动作分类放在无循环依赖的 classify 子包，供 mindfs 等被 controlsync
// 引用的包直接复用；本包通过类型别名保持同一套名字与方法。

type Action = classify.Action

const (
	ActionRead = classify.ActionRead

	ActionSessionCreate = classify.ActionSessionCreate
	ActionSessionSend   = classify.ActionSessionSend

	ActionSessionFork    = classify.ActionSessionFork
	ActionSessionCompact = classify.ActionSessionCompact
	ActionSessionArchive = classify.ActionSessionArchive
	ActionSessionRepoint = classify.ActionSessionRepoint

	ActionProjectRouterStatus       = classify.ActionProjectRouterStatus
	ActionProjectRouterSelect       = classify.ActionProjectRouterSelect
	ActionProjectRouterCreate       = classify.ActionProjectRouterCreate
	ActionProjectRouterEditDocument = classify.ActionProjectRouterEditDocument
	ActionProjectRouterRenewRead    = classify.ActionProjectRouterRenewRead
	ActionProjectRouterRenewTask    = classify.ActionProjectRouterRenewTask
	ActionProjectRouterTakeover     = classify.ActionProjectRouterTakeover

	ActionTaskCreate      = classify.ActionTaskCreate
	ActionTaskMessage     = classify.ActionTaskMessage
	ActionTaskStart       = classify.ActionTaskStart
	ActionTaskMutation    = classify.ActionTaskMutation
	ActionTaskArchive     = classify.ActionTaskArchive
	ActionTaskComplete    = classify.ActionTaskComplete
	ActionTaskCancel      = classify.ActionTaskCancel
	ActionTaskReopen      = classify.ActionTaskReopen
	ActionWorkflowCreate  = classify.ActionWorkflowCreate
	ActionWorkflowPatch   = classify.ActionWorkflowPatch
	ActionWorkflowPublish = classify.ActionWorkflowPublish
	ActionScheduleCreate  = classify.ActionScheduleCreate
	ActionScheduleUpdate  = classify.ActionScheduleUpdate
	ActionScheduleRun     = classify.ActionScheduleRun

	ActionTaskRetryNode     = classify.ActionTaskRetryNode
	ActionTaskSkipNode      = classify.ActionTaskSkipNode
	ActionTaskCancelNode    = classify.ActionTaskCancelNode
	ActionTaskPatchRunGraph = classify.ActionTaskPatchRunGraph
	ActionTaskSpawn         = classify.ActionTaskSpawn

	ActionSessionDelete            = classify.ActionSessionDelete
	ActionTaskDelete               = classify.ActionTaskDelete
	ActionTaskTerminate            = classify.ActionTaskTerminate
	ActionWorkflowPublishGlobal    = classify.ActionWorkflowPublishGlobal
	ActionWorkflowPublishOverwrite = classify.ActionWorkflowPublishOverwrite
	ActionWorkflowDelete           = classify.ActionWorkflowDelete
	ActionScheduleDelete           = classify.ActionScheduleDelete

	ActionTaskTakeover              = classify.ActionTaskTakeover
	ActionTaskRename                = classify.ActionTaskRename
	ActionTaskUnarchive             = classify.ActionTaskUnarchive
	ActionTaskSummarize             = classify.ActionTaskSummarize
	ActionServiceStop               = classify.ActionServiceStop
	ActionBillingSpend              = classify.ActionBillingSpend
	ActionExternalPublish           = classify.ActionExternalPublish
	ActionProjectDirection          = classify.ActionProjectDirection
	ActionSecretCreate              = classify.ActionSecretCreate
	ActionSecretRotate              = classify.ActionSecretRotate
	ActionPermissionModify          = classify.ActionPermissionModify
	ActionSessionMaintenanceRescue  = classify.ActionSessionMaintenanceRescue
	ActionSessionMaintenanceRestore = classify.ActionSessionMaintenanceRestore
	ActionWorktreeTeardown          = classify.ActionWorktreeTeardown
	ActionCreateApproval            = classify.ActionCreateApproval
	ActionWorkflowSave              = classify.ActionWorkflowSave
)

type Layer = classify.Layer

const (
	LayerRead           = classify.LayerRead
	LayerCollab         = classify.LayerCollab
	LayerWrite          = classify.LayerWrite
	LayerWorkerSchedule = classify.LayerWorkerSchedule
	LayerHighRisk       = classify.LayerHighRisk
)

type R02Boundary = classify.R02Boundary

const (
	R02DeleteData       = classify.R02DeleteData
	R02StopService      = classify.R02StopService
	R02Spend            = classify.R02Spend
	R02ExternalPublish  = classify.R02ExternalPublish
	R02ProductDirection = classify.R02ProductDirection
	R02KeyManagement    = classify.R02KeyManagement
	R02ModifyPermission = classify.R02ModifyPermission
)

func R02Boundaries() []R02Boundary { return classify.R02Boundaries() }

type ClassifyFlags = classify.ClassifyFlags
type ActionClass = classify.ActionClass

func Classify(action Action, flags ClassifyFlags) (ActionClass, bool) {
	return classify.Classify(action, flags)
}

func NeedsApproval(action Action, flags ClassifyFlags, role ActorRole) (bool, bool) {
	return classify.NeedsApproval(action, flags, classify.ActorRole(role))
}
