package kanban

import (
	"context"
	"strings"
	"sync"

	"mindfs/server/internal/sessionmaintenance"
)

// ActivityBroadcaster 接收活动流生命周期事件。生产实现是 api 层的 StreamHub
// 适配器；nil 时静默（单测/老装配行为不变）。
type ActivityBroadcaster interface {
	ActivityCreated(activity *TaskActivity)
	ActivityUpdated(activity *TaskActivity, changes map[string]any)
}

// TaskMessageBroadcaster 广播任务对话消息（message_queue 真值）的生命周期
// 事件。独立于 ActivityBroadcaster：新运行时不再产生 activity 事件，前端
// 按 task.message.* 事件重拉 /messages 与转录。装配期注入；nil 时静默。
type TaskMessageBroadcaster interface {
	TaskMessageQueued(message TaskMessage)
	TaskMessageCancelled(message TaskMessage)
}

// ActivityWorkflowExecutor 是 Router 交给工作流运行层的端口：只负责把 Run
// 唤醒/推进，终态由运行层在真正结算的那一步回写（settle）。
//
// 这里刻意不返回 summary：唤醒是异步的，唤醒后立刻返回一个总结会把
// 「已经开始」误报成「已经完成」——2026-11-14 实测过：占位回复在 0ms 就变成
// completed，而节点还在跑，之后也没人再回写。
type ActivityWorkflowExecutor interface {
	ExecuteActivityWorkflow(ctx context.Context, task Task, run *Runflow) error
}

// TurnSelection 是一条用户留言上显式选择的执行档位。空字段表示沿用会话 /
// Router 的既有默认，而不是「显式选择空值」。
type TurnSelection struct {
	Agent       string
	Model       string
	Effort      string
	FastService string
	Mode        string
}

func (s TurnSelection) normalized() TurnSelection {
	s.Agent = strings.TrimSpace(s.Agent)
	s.Model = strings.TrimSpace(s.Model)
	s.Effort = strings.TrimSpace(s.Effort)
	s.FastService = strings.TrimSpace(s.FastService)
	s.Mode = strings.TrimSpace(s.Mode)
	return s
}

func (s TurnSelection) empty() bool {
	return s.Agent == "" && s.Model == "" && s.Effort == "" && s.FastService == "" && s.Mode == ""
}

// ActivityBranchResolver 在创建 Run 前解析合并目标分支（D11：运行期绝不隐式
// 回落 main）。生产装配指向 Service.snapshotRunIntegrationBranch；nil 时留空，
// 只对不需要独立 worktree 的图安全。
type ActivityBranchResolver func(ctx context.Context, task Task, graph WorkflowDefinition) (string, error)

// ActivityRunLifecycle 是「新留言开始新一轮」的状态机端口。
//
// 它把 D3「每任务至多一个非终态 Run / 一个活动执行」落到执行入口：直接建新 Run
// 会被 task_execution_engines 的绑定守卫拒绝，或者建成一条任务已处于终态、driver
// 永不推进的僵尸 Run。supersede=false 时只做守卫（直连回合不冻结旧 Run）；
// supersede=true 时把停在 waiting_user 的旧 Run 冻结为 superseded 并复位任务状态。
type ActivityRunLifecycle interface {
	PrepareNewUserTurn(ctx context.Context, task Task, supersede bool) error
}

// ActivityNodeAnswerer 是「把用户答复交回停住的节点」的执行端口：重开一次
// 尝试、带着答复重跑，并返回新的 RunflowNode。created=false 表示这条答复此前
// 已经交过（同一答复活动的重放），回执不能声称又重跑了一次。
type ActivityNodeAnswerer interface {
	AnswerWaitingWorkflowNode(ctx context.Context, rootID, taskID, runflowNodeID, body, activityID string) (RunflowNode, bool, error)
}

type ActivityNodeSessionAnswerer interface {
	AnswerWaitingWorkflowNodeWithSession(ctx context.Context, rootID, taskID, runflowNodeID, body, activityID, sessionMode, sessionKey string) (RunflowNode, bool, error)
}

type ActivityService struct {
	tasks      *TaskStore
	activities *ActivityStore
	workflows  *WorkflowStore
	// localWorkflows / mirrorWorkflows are the worker data-plane stores used by
	// version resolution after the control-plane store misses. Nil on
	// controller/edge and in legacy tests.
	localWorkflows  *WorkflowStore
	mirrorWorkflows *WorkflowStore
	// workflowRemote 在本地解析 miss 时拉取主控目录（TTL 内有缓存）。
	// 仅 worker 装配；nil 时解析行为与改造前一致。
	workflowRemote    WorkflowCatalogPuller
	recommender       *WorkflowRecommender
	broadcaster       ActivityBroadcaster
	// taskMessageBroadcaster 广播任务消息的入队/取消；nil 静默。
	taskMessageBroadcaster TaskMessageBroadcaster
	executor               ActivityWorkflowExecutor
	branch                 ActivityBranchResolver
	lifecycle              ActivityRunLifecycle
	nodeAnswerer           ActivityNodeAnswerer
	questionDeliverer      NodeQuestionDeliverer
	// nodeRetrier 是主动监管的「重试失败节点」端口；nil 时 retry_node 明确失败。
	nodeRetrier ActivityNodeRetrier
	// runResumer 是主动监管的「唤醒停住的 Run」端口；nil 时 resume_run 明确失败。
	runResumer ActivityRunResumer
	// runCanceller 是取消两档的端口；nil 时 cancel_node/cancel_run 明确失败。
	runCanceller ActivityRunCanceller
	// taskMover 是暂停/恢复端口（pause_task / resume_run 对 paused 任务）；nil 时明确失败。
	taskMover ActivityTaskMover
	// nodeAdmin 是节点级管理（改档 / 跳过）的端口；nil 时两个动作明确失败。
	nodeAdmin ActivityNodeAdmin
	// commentAdmin 是排队留言撤回端口；nil 时 withdraw_comment 明确失败。
	commentAdmin ActivityCommentAdmin
	// nodeInterrupter 是「只打断在跑节点当前回合」的端口；nil 时 interrupt_node 明确失败。
	nodeInterrupter ActivityNodeInterrupter
	// completion 是 complete_task 的应用端口（证据门 + 收尾）；nil 时明确失败。
	completion CompletionApplier
	// router 是 shadow 观察端口。nil（单测/老装配）时行为与改造前完全一致；
	// shadow 只读、只记账，不改变本函数的任何返回值或副作用。
	router *RouterService
	// cardNotifier 把等待回答的提问推到外部通道（飞书等）。nil = 通道关闭。
	cardNotifier CardNotifier
	// turnWG 跟踪本服务派发的异步回合，供测试/停机收尾等待。nil 时不跟踪。
	// 每轮的 Add 都在启动 goroutine 之前同步完成，Wait 不会与 Add 抢跑。
	turnWG *sync.WaitGroup
	// sessionTurnCanceller 是「按会话打断当前回合」的端口（人工终止任务用）。
	// nil（单测 / 老装配）时终止只结算已经无人推进的回复行。
	sessionTurnCanceller func(ctx context.Context, rootID, sessionKey string) error
	// commentSteerer 是「把留言直接送进运行中会话」的端口（批次 4 / D4）。
	// nil 或 rejected 时保持既有 FIFO：节点收尾再投递。
	commentSteerer ActivityCommentSteerer
	// terminations 是「这一轮是被用户终止的」共享登记簿：终止由 HTTP 侧现建的
	// 实例写、收尾由跑回合的实例读，所以状态挂在共享对象上（见 TurnTerminations）。
	terminations *TurnTerminations
	// inspectionDedupe 是「巡检零变化不重复出声」的共享登记簿（S5），共享理由
	// 与 terminations 相同：每次 ActivityServiceForRoot 都是新实例。
	inspectionDedupe *InspectionDedupe
	// worktreeFinisher 是 Router 收尾端口。nil 时 router_finish_worktree 明确报错。
	worktreeFinisher ActivityWorktreeFinisher
	// sessionMaintainer 是 Router 会话维护端口。nil 时相关工具显式报错。
	sessionMaintainer ActivitySessionMaintainer
	// sessionRepointer 是 Router 会话改目录端口。nil 时 repoint_session 显式报错。
	sessionRepointer ActivitySessionRepointer
	// taskCardNotify 让看板在提问卡出现/收口时立刻重拉任务卡。提问卡本身只广播
	// task.activity.*，而看板只认 task.updated；没有这一拍，卡上「等你回答」
	// 徽标要等下一次别的事件才出现/消失（router ask 不写 aux 标志，尤其明显）。
	taskCardNotify func(ctx context.Context, rootID, taskID string)
	// approvalCreator 是 Router create_approval 的 L3 审批落库端口。M4 落库前
	// 生产未装配，此时动作显式返回 ErrApprovalStoreNotReady。
	approvalCreator ApprovalCreator
	// approvalUser 提供审批类 pending_asks 的用户 ID（由 Service 装配线传入）。
	// 空时审批类待办落不了库 —— 显式失败，不静默归属到任何人。
	approvalUser func() string
	// routerLocalNodeID 是本机在节点表里的身份，Router 创建审批卡时用来绑定
	// 执行目标节点。空值表示旧测试/未装配，保持既有行为。
	routerLocalNodeID string
	// nodeRestorer 是 Router 节点恢复端口（router_resume_node）；nil 时明确失败。
	nodeRestorer ActivityNodeRestorer
}

// ActivityWorktreeFinisher 是 Router 的收尾端口，由 kanban.Service 实现并装配期注入。
type ActivityWorktreeFinisher interface {
	BeginFinishWorktree(ctx context.Context, in BeginFinishInput) (TaskDetail, error)
	FinishTaskWorktree(ctx context.Context, in FinishWorktreeInput) (FinishWorktreeResult, error)
}

// SetWorktreeFinisher 挂上收尾端口，装配期调用一次。
func (s *ActivityService) SetWorktreeFinisher(f ActivityWorktreeFinisher) {
	if s != nil {
		s.worktreeFinisher = f
	}
}

// SetTaskCardNotifier 挂上「任务卡内容变了」的通知端口，装配期调用一次。
// nil 时退化为旧行为（只有活动事件，看板不重拉）。
func (s *ActivityService) SetTaskCardNotifier(f func(ctx context.Context, rootID, taskID string)) {
	if s != nil {
		s.taskCardNotify = f
	}
}

// notifyTaskCard 通知看板重拉这张卡；调用点都是「提问卡的生命周期变了」。
// 取不到任务时静默跳过：看板还有下一次整包刷新兜底，不让通知失败影响主流程。
func (s *ActivityService) notifyTaskCard(ctx context.Context, taskID string) {
	if s == nil || s.taskCardNotify == nil || s.tasks == nil {
		return
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	rootID := strings.TrimSpace(s.tasks.root.ID)
	if task, err := s.tasks.GetTask(ctx, taskID); err == nil {
		if v := strings.TrimSpace(task.RootID); v != "" {
			rootID = v
		}
	}
	s.taskCardNotify(ctx, rootID, taskID)
}

// ActivitySessionMaintainer 是 Router 的无损会话维护端口，由 usecase.Service 实现。
type ActivitySessionMaintainer interface {
	SessionMaintenanceDiagnose(ctx context.Context, rootID string) (sessionmaintenance.Report, error)
	SessionMaintenanceCleanLocks(ctx context.Context) (sessionmaintenance.LockResult, error)
	SessionMaintenanceCleanImages(ctx context.Context, rootID, sessionKey string) ([]sessionmaintenance.CleanResult, error)
	SessionMaintenancePurgeEmpty(ctx context.Context, rootID, sessionKey string, confirm bool) ([]sessionmaintenance.CleanResult, error)
	SessionMaintenanceRescue(ctx context.Context, rootID, sessionKey string, confirm bool) ([]sessionmaintenance.RescueResult, error)
	SessionMaintenanceRestore(ctx context.Context, rootID, sessionKey string, confirm bool) ([]sessionmaintenance.RestoreResult, error)
}

// SetSessionMaintainer 装配会话维护端口。
func (s *ActivityService) SetSessionMaintainer(port ActivitySessionMaintainer) {
	if s != nil {
		s.sessionMaintainer = port
	}
}

// SessionRepointInput 是 Router repoint_session 的应用入参。root 来自任务记录，
// 不信任模型传参；target_path 留空表示项目主 checkout。
type SessionRepointInput struct {
	RootID     string
	SessionKey string
	TargetPath string
}

// ActivitySessionRepointer 由 usecase 侧实现，kanban 只调用它，不复制转录搬移逻辑。
type ActivitySessionRepointer interface {
	RepointSessionForRouter(ctx context.Context, in SessionRepointInput) error
}

// SetSessionRepointer 装配会话改目录端口。
func (s *ActivityService) SetSessionRepointer(port ActivitySessionRepointer) {
	if s != nil {
		s.sessionRepointer = port
	}
}

// SetSessionTurnCanceller 装配会话打断端口。nil 时终止退化成只结算回复行。
func (s *ActivityService) SetSessionTurnCanceller(fn func(ctx context.Context, rootID, sessionKey string) error) {
	if s == nil {
		return
	}
	s.sessionTurnCanceller = fn
}

// SetTurnTerminations 挂上跨实例共享的终止登记簿。装配期调用一次。
// nil 不覆盖默认实例：老装配 / 单测至少还能用本地那份。
func (s *ActivityService) SetTurnTerminations(t *TurnTerminations) {
	if s == nil || t == nil {
		return
	}
	s.terminations = t
}

// SetCardNotifier installs the outbound card channel for waiting questions.
func (s *ActivityService) SetCardNotifier(n CardNotifier) { s.cardNotifier = n }

// NewActivityService builds the service for one task node. workflows/recommender
// may be nil for workflow_choice=disabled; other choices then fail visibly.
func NewActivityService(tasks *TaskStore, workflows *WorkflowStore, recommender *WorkflowRecommender) *ActivityService {
	// terminations / inspectionDedupe 默认非 nil：单测直接构造实例时也要能「终止」
	// 与「判巡检重复」。生产装配会把它们换成 Service 上那两份共享登记簿
	// （ActivityServiceForRoot 每次新建实例）。
	svc := &ActivityService{
		tasks:            tasks,
		workflows:        workflows,
		recommender:      recommender,
		terminations:     newTurnTerminations(),
		inspectionDedupe: newInspectionDedupe(),
	}
	if tasks != nil {
		svc.activities = NewActivityStore(tasks.db)
	}
	return svc
}

// SetBroadcaster 装配广播适配器。装配期调用一次。
func (s *ActivityService) SetBroadcaster(b ActivityBroadcaster) {
	if s != nil {
		s.broadcaster = b
	}
}

// SetTaskMessageBroadcaster 装配任务消息广播端口。装配期调用一次；nil 静默。
func (s *ActivityService) SetTaskMessageBroadcaster(b TaskMessageBroadcaster) {
	if s != nil {
		s.taskMessageBroadcaster = b
	}
}

// SetWorkflowExecutor 装配 Runflow 执行端口。装配期调用一次。
func (s *ActivityService) SetWorkflowExecutor(e ActivityWorkflowExecutor) {
	if s != nil {
		s.executor = e
	}
}

// SetApprovalCreator 装配 L3 审批落库端口。装配期调用一次。
func (s *ActivityService) SetApprovalCreator(creator ApprovalCreator) {
	if s != nil {
		s.approvalCreator = creator
	}
}

// SetApprovalUserProvider 装配审批类 pending_asks 的用户 ID 提供者。装配期调用一次。
func (s *ActivityService) SetApprovalUserProvider(fn func() string) {
	if s != nil {
		s.approvalUser = fn
	}
}

// approvalUserID 返回审批类待办的用户 ID；空串表示未装配。审批类 pending_asks
// 必须有用户身份（校验器拒绝空 UserID），创建方据此显式失败。
func (s *ActivityService) approvalUserID() string {
	if s == nil || s.approvalUser == nil {
		return ""
	}
	return strings.TrimSpace(s.approvalUser())
}

// ActivityNodeRestorer 是 Router 的节点恢复端口（router_resume_node），由
// kanban.Service 实现并装配期注入。nil 时 restore_node 明确失败。
// SetNodeStatusForRouter 挂在同一个端口上（router_reconcile_node）：两者都是
// 「Router 对节点状态的裁决权」，共用一条装配线比多一条 nil 检查便宜。
type ActivityNodeRestorer interface {
	RestoreWorkflowNodeForRouter(ctx context.Context, rootID, taskID, runflowNodeID, reason string) error
	SetNodeStatusForRouter(ctx context.Context, rootID, taskID, runflowNodeID, status, reason string) error
}

// ActivityNodeInterrupter 是「只打断在跑节点当前回合」的端口。单独一个接口而不是
// 挂到 ActivityRunCanceller 上：取消与打断是两档语义，混在一起会让已有的取消端口
// 实现在升级后静默变成「打断」——那正是 #22 场景里「停了但没停掉」的老坑。
// nil 时 interrupt_node 明确报错。
type ActivityNodeInterrupter interface {
	InterruptWorkflowNodeForRouter(ctx context.Context, rootID, taskID, runflowNodeID, reason string) error
}

// SetNodeRestorer 挂上节点恢复端口，装配期调用一次。
func (s *ActivityService) SetNodeRestorer(r ActivityNodeRestorer) {
	if s != nil {
		s.nodeRestorer = r
	}
}

// SetNodeInterrupter 挂上「打断在跑节点回合」端口，装配期调用一次。
func (s *ActivityService) SetNodeInterrupter(i ActivityNodeInterrupter) {
	if s != nil {
		s.nodeInterrupter = i
	}
}

// SetWorkflowSources 装配 worker 的本地草稿库与镜像库。controller/edge 不调用；
// 两者都为 nil 时版本解析只在控制面库里找，行为与改造前一致。
func (s *ActivityService) SetWorkflowSources(local, mirror *WorkflowStore) {
	if s == nil {
		return
	}
	s.localWorkflows = local
	s.mirrorWorkflows = mirror
}

// SetWorkflowRemote 装配主控目录拉取端口。仅 worker 调用；nil 时解析 miss
// 直接返回可见错误，不发起网络请求。
func (s *ActivityService) SetWorkflowRemote(p WorkflowCatalogPuller) {
	if s == nil {
		return
	}
	s.workflowRemote = p
}

// SetBranchResolver 装配 Run 创建时的合并目标解析器。装配期调用一次。
func (s *ActivityService) SetBranchResolver(r ActivityBranchResolver) {
	if s != nil {
		s.branch = r
	}
}

// SetRouter 装配 shadow 观察端口。Mode=off 时调用方传 nil，本服务不做任何
// 额外读取，旧路径零变化。
func (s *ActivityService) SetRouter(router *RouterService) {
	if s != nil {
		s.router = router
	}
}

// SetTurnTracker 让调用方等待本服务派发的异步回合退出（测试收尾/停机用）。
// 装配期调用一次；nil 时回合不登记。
func (s *ActivityService) SetTurnTracker(wg *sync.WaitGroup) {
	if s != nil {
		s.turnWG = wg
	}
}

// SetRunLifecycle 装配「新一轮留言」的状态机端口。装配期调用一次；nil 时
// 维持历史行为（不守 D3，由 Run 创建守卫兜底）。
func (s *ActivityService) SetRunLifecycle(l ActivityRunLifecycle) {
	if s != nil {
		s.lifecycle = l
	}
}

// SetNodeAnswerer 装配「答复停住的节点」端口。装配期调用一次；nil 时该动作
// 明确失败（而不是假装成功），占位回复会显示原因。
func (s *ActivityService) SetNodeAnswerer(a ActivityNodeAnswerer) {
	if s != nil {
		s.nodeAnswerer = a
	}
}

// SetNodeQuestionDeliverer 装配 Router 代答 Node 提问的会话投递端口。
func (s *ActivityService) SetNodeQuestionDeliverer(d NodeQuestionDeliverer) {
	if s != nil {
		s.questionDeliverer = d
	}
}
