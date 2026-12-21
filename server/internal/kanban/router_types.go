package kanban

import (
	"context"
	"strings"
	"time"
)

// Task Router shared types between service, runtime adapter and HTTP.
// 配置段（RouterMode / RouterConfig 及其收敛方法）在 router_config.go。

// ---- 作用域（P1 只实现 task；全局 Router 预留） ----

type RouterScope string

const (
	RouterScopeTask    RouterScope = "task"
	RouterScopeProject RouterScope = "project"
	RouterScopeGlobal  RouterScope = "global"
)

type RouterBinding struct {
	Scope      RouterScope
	OwnerID    string // task_id / root_id / ""
	SessionKey string
}

type RouterResolver interface {
	Resolve(ctx context.Context, task Task) (RouterBinding, error)
}

// ---- 触发与决策 ----

type RouterTriggerKind string

const (
	RouterTriggerUserMessage RouterTriggerKind = "user_message"
	RouterTriggerRunSettled  RouterTriggerKind = "run_settled"       // P2
	RouterTriggerRunFailed   RouterTriggerKind = "run_failed"        // P2
	RouterTriggerGateWaiting RouterTriggerKind = "gate_waiting"      // P2
	RouterTriggerRunStalled  RouterTriggerKind = "run_stalled"       // P2
	RouterTriggerStartup     RouterTriggerKind = "startup_reconcile" // P1
	// 证据门：complete_task 被拒、缺口已落账，等 Router 补做或交还用户。
	RouterTriggerCompletionBlocked RouterTriggerKind = "completion_blocked"
	// W2：一段任务绑定会话的回合结束（不只是 Run 结算）。它让 Router 有机会给
	// 直连回合、节点回合、带外回合写一段可读总结并跟进。
	RouterTriggerTurnSettled RouterTriggerKind = "turn_settled"
	// W3：重启把在飞回合带走；回复已被结算成 cancelled，但任务还停在 running。
	RouterTriggerTurnInterrupted RouterTriggerKind = "turn_interrupted"
	// W3：输出水位 10 分钟没动、又没有活着的回合在回复。
	RouterTriggerTurnStalled RouterTriggerKind = "turn_stalled"
	// W3：长任务每 30 分钟产生一条进度探针，避免长时间没有用户可见汇报。
	RouterTriggerTurnHeartbeat RouterTriggerKind = "turn_heartbeat"
	// W3：任务说自己 running，但既没有 open 节点也没有在回复的会话。
	RouterTriggerTaskOrphaned RouterTriggerKind = "task_orphaned"
	// M3：Worker 自认为超出 L2 自管范围的写操作，升级给 Router 裁决。
	RouterTriggerWorkerRequest RouterTriggerKind = "worker_request"
)

type RouterTrigger struct {
	Kind           RouterTriggerKind
	TaskID         string
	RootID         string
	UserActivityID string
	PlaceholderID  string
	TriggerRef     string // run_id / node_run_id / 任务消息 ID / ""
	// UserMessage 是新运行时的用户留言载荷（message_queue 消息）。非 nil 时
	// brief 与 apply 都不回读 task_activities；UserActivityID 留空，
	// TriggerRef 携带消息 ID 作为稳定关联 ID。
	UserMessage *RouterUserMessage
	// TurnID 为空时由 RouterService 生成；恢复/重试时调用方复用已落库的值。
	TurnID string
	// Mode 是入队时的 Router 模式（shadow 只观察，route 真正应用动作）。
	// 为空时按 shadow 处理，保持老调用方语义。
	Mode RouterMode
	// Agent 是本轮用户显式选择的 Router Agent；空值沿用 RouterConfig.Agent。
	Agent string
	// Model 是本轮用户显式选择的 Router 模型；空值沿用 RouterConfig.Model。
	Model string
	// Effort 是本轮用户显式选择的推理档位；空值沿用 RouterConfig.Effort。
	Effort       string
	Brief        *SituationBrief     // shadow: legacy 分发前快照；route 在消费时重新构建
	LegacyAction *RouterLegacyAction // shadow only
	// Event 非 nil 即 coordinate 运行期事件回合；用户留言恒为 nil。
	Event *RouterEvent
}

type RouterLegacyAction struct {
	Kind            string `json:"kind"` // workflow|direct|none|failed
	WorkflowID      string `json:"workflow_id,omitempty"`
	WorkflowVersion string `json:"workflow_version,omitempty"`
	RunID           string `json:"run_id,omitempty"`
	Error           string `json:"error,omitempty"`
}

// RouterUserMessage 是用户留言的稳定载荷：ID 即 message_queue 消息 ID，
// 同时充当对话里的稳定关联/幂等 ID。
type RouterUserMessage struct {
	ID                string    `json:"id"`
	Body              string    `json:"body"`
	WorkflowChoice    string    `json:"workflow_choice,omitempty"`
	WorkflowVersionID string    `json:"workflow_version_id,omitempty"`
	At                time.Time `json:"at"`
}

type RouterActionKind string

const (
	RouterActionSay           RouterActionKind = "say"
	RouterActionRunWorkflow   RouterActionKind = "run_workflow"
	RouterActionMessageAgent  RouterActionKind = "message_agent"
	RouterActionAskUser       RouterActionKind = "ask_user"
	RouterActionSilent        RouterActionKind = "silent"
	RouterActionDeliver       RouterActionKind = "deliver_to_active_run"
	RouterActionAnswerWaiting RouterActionKind = "answer_ask"
	// RouterActionComplete 是 Router 宣告「这一轮做完了」的唯一动作。它只是
	// 意图：能不能收尾由完成契约的证据门判定，不由动作本身成立。
	RouterActionComplete RouterActionKind = "complete_task"
	// 主动监管（S1/S2）：重试一个已判定为「可重试」的失败节点，或把情况
	// 直接告诉用户。两者都只在带 supervision 块的事件回合可用。
	RouterActionRetryNode  RouterActionKind = "retry_node"
	RouterActionNotifyUser RouterActionKind = "notify_user"
	// S3：唤醒一个还有 open 节点、但没有回合在跑的 Run；把机器停手交还给用户。
	RouterActionResumeRun RouterActionKind = "resume_run"
	// 执行层控制：pause_task 是中间态（可 resume_run），与 cancel（终态）分离。
	// G-WTQ：pause_run / resume_task 已删除 —— 任务的暂停/恢复不进 Router 动作面。
	RouterActionPauseTask RouterActionKind = "pause_task"
	RouterActionEscalate  RouterActionKind = "escalate"
	// W1 取消两档（2026-11-21 用户裁定「解禁 cancel」）：最小够用原则 ——
	// 能停一个节点就不要停整轮；取消任务本身属用户面控制，不是 Router 动作
	// （G-WTQ 删除 cancel_task）。
	RouterActionCancelNode RouterActionKind = "cancel_node"
	// RouterActionInterruptNode 只打断在跑的那一回合，不改行状态、不杀进程。
	// 与 cancel_node 的区别就在「留不留现场」：cancel_node 打断 + 终止 + 落
	// cancelled；interrupt_node 让节点继续 running，Router 随后可以另作处置。
	RouterActionInterruptNode RouterActionKind = "interrupt_node"
	// RouterActionSendToNode 把 Router 自己的话送进某个节点的会话。deliver 投递的
	// 是**来源用户留言**的正文（工具里的 body 参数从来没用上），且没有来源留言的
	// 回合直接报错 —— Router 因此只能转述、不能说话。这一条补的就是「说话」。
	RouterActionSendToNode RouterActionKind = "send_to_node"
	// set_node_model / skip_node 是 W2 的节点级管理动作：目标是节点 ID（不是
	// RunflowNode 行），因为改档与跳过都发生在「下一 attempt」而不是某一行上。
	RouterActionSetNodeModel RouterActionKind = "set_node_model"
	RouterActionSkipNode     RouterActionKind = "skip_node"
	// set_node_session（G-ZM P1.3）：把同 task 的活会话绑到未成功收尾节点的
	// 最新 attempt 行上。只改那一行的 session_key，不自动续跑；目标由动作携带，
	// apply 阶段以存储层最新 attempt 为准。
	RouterActionSetNodeSession RouterActionKind = "set_node_session"
	// RouterActionPatchRun 直接编辑当前 Run 的未触发子图（节点、边、prompt、harness、model）。
	// 用户已裁定「全部直接应用」，但它只在用户消息 / 节点卡片回合可用；runtime-event 回合继续拒绝。
	RouterActionPatchRun RouterActionKind = "patch_run"
	// W3：把 Router 起草的 workflow 固化进目录。项目级新条目直接发布；全局条目
	// 与「改已有」落一张待批准卡，人在任务详情里批准后才写控制面。
	RouterActionSaveWorkflow RouterActionKind = "save_workflow"
	// request_save_workflow_from_runflow 只发起「把当前 Runflow 另存为 Workflow」
	// 的审批请求：卡片钉住 Runflow revision 与图摘要，决议只能由用户在 CLI/UI 上做。
	// Router 工具面没有对应的批准/拒绝动作。
	RouterActionRequestWorkflowSave RouterActionKind = "request_save_workflow_from_runflow"
	// finish_worktree 把任务遗留的 linked worktree 收掉：begin 起一轮带显式
	// pathspec 的收尾回合（commit/merge 在回合里发生，没有单独的 commit 按钮），
	// teardown 只做机械清场。status 是只读，不落 action。
	RouterActionFinishWorktree RouterActionKind = "finish_worktree"
	// session_maintenance 只做无损维护：诊断 / 清死 PID 锁 / 清图片 / 删空会话；后两项改历史，purge_empty 需确认。
	RouterActionSessionMaintenance RouterActionKind = "session_maintenance"
	// repoint_session 把当前任务的一条会话搬到指定目录（留空 = 项目主 checkout）；属写动作（关 agent pool、搬转录、推进游标），不能与同轮执行/收尾并排。
	RouterActionRepointSession RouterActionKind = "repoint_session"
	RouterActionCancelRun      RouterActionKind = "cancel_run"
	// RouterActionRestoreNode 是运维/Router 修正：节点被标为 cancelled/unknown
	// 但 worker 实际仍在运行或可以重试，恢复到 queued 让它重新进入可追踪状态。
	RouterActionRestoreNode RouterActionKind = "restore_node"
	// RouterActionSetNodeStatus 消除节点上的临时状态：Router 读过节点会话、判清
	// 实际发生了什么之后，把 cancelled/unknown/fail 定到 queued/success/fail/skipped。
	// 与 restore_node 的分工：restore 只有「回到 queued 重排」一条出路；活已经干完
	// 只是结论没记下来的节点，正确动作是定成 success 让下游继续。
	RouterActionSetNodeStatus RouterActionKind = "set_node_status"
	// RouterActionReconcileNodeState 只校正 Run 投影：把 node_states_json 对齐到
	// RunflowNode 行事实。它不改执行 —— 不碰行、不唤醒 driver、不改任务状态；要改变
	// 执行仍然走 cancel / retry / restore / set_node_status。
	RouterActionReconcileNodeState RouterActionKind = "reconcile_node_state"
	// W1 T3：登记这一轮的验收项。它不是收尾动作，只是把「做完的样子」写下来，
	// 供 complete_task 的证据门逐条核对。
	RouterActionRecordAcceptance RouterActionKind = "record_acceptance"
	// M3：Router 把一次需要人确认的 L3 动作落成审批卡，而不是自己直接执行。
	RouterActionCreateApproval RouterActionKind = "create_approval"
	// RouterActionWithdrawComment 撤回一条还没投递的排队留言：把它从投递队列
	// 摘掉并留下可见记录。已经投出去的正文不受影响（那已经是会话里的事实）。
	RouterActionWithdrawComment RouterActionKind = "withdraw_comment"
	// rename_task 是任务元数据动作：把首条留言概括成任务名。只在任务还没有
	// 名字时生效（用户起过的名字永远不覆盖），失败不影响同轮的执行动作。
	RouterActionRenameTask RouterActionKind = "rename_task"
)

// run_workflow 的会话模式（2026-11-20 用户决策）：默认新开一段会话；
// continue 接续任务最近实际在用的那条会话。
const (
	RouterSessionModeNew      = "new"
	RouterSessionModeContinue = "continue"
)

type RouterAction struct {
	Seq        int              `json:"seq"`
	Kind       RouterActionKind `json:"kind"`
	Body       string           `json:"body,omitempty"`    // say / message_agent / deliver / answer
	Purpose    string           `json:"purpose,omitempty"` // chat|progress
	WorkflowID string           `json:"workflow_id,omitempty"`
	VersionID  string           `json:"version_id,omitempty"`
	Question   string           `json:"question,omitempty"`
	// Answers 只对 ask_user 关卡分支有意义：q_0/q_1… → 这张开着的提问卡
	// 的答案。apply 走 AnswerQuestionCardWithSource(answered_by=router)；AnsweredCardID 绑定被关的卡。
	Answers        map[string]string `json:"answers,omitempty"`
	AskID          string            `json:"ask_id,omitempty"`
	AnsweredCardID string            `json:"answered_card_id,omitempty"`
	Options        []string          `json:"options,omitempty"`
	RunID          string            `json:"run_id,omitempty"`
	// RunflowNodeID 是 answer_ask / retry_node / retry_direct 的目标：工具在
	// 当轮就把它解析成具体行（retry_direct 带的是回复活动 ID），apply 阶段不再
	// 重新判定「哪个节点在等我答复 / 该重试哪一行 / 哪条回复卡住了」。
	RunflowNodeID string `json:"node_run_id,omitempty"`
	// NodeID 是 set_node_model / skip_node / deliver 的目标节点（图里的节点 ID）。
	NodeID string `json:"node_id,omitempty"`
	// CommentID 只对 withdraw_comment 有意义：要撤回的那条排队留言
	// （task_activities 与 message_queue 的同一 ID）。工具在当轮就按
	// brief.execution.pending_comments 解析成具体行，apply 不再重新猜。
	CommentID string `json:"comment_id,omitempty"`
	// Broadcast 只对 deliver 有意义：显式把留言投给当轮全部活动 Agent 节点。
	// 为空时 NodeID 必须唯一指向一个节点；两者都不写只兼容「恰好一个活动节点」。
	Broadcast bool `json:"broadcast,omitempty"`
	// Model 只对 set_node_model 有意义：写进节点 params.model 的模型档。
	Model string `json:"model,omitempty"`
	// Status 只对 set_node_status 有意义：要把节点定到的真实结论
	// （queued|success|fail|skipped）。前状态与时间由系统记录，这里只带目标。
	Status string `json:"status,omitempty"`
	// SessionKey 对 set_node_session 是要绑定的目标会话（同 task 关联集内）；
	// 对 session_maintenance / repoint_session 沿用既有语义。
	BoundSessionKey string `json:"bound_session_key,omitempty"`
	SessionMode     string `json:"session_mode,omitempty"`
	Reopen          bool   `json:"reopen,omitempty"`
	FinishMode      string `json:"finish_mode,omitempty"` // finish_worktree: begin|teardown
	// MaintenanceAction / SessionKey / Confirm 只对 session_maintenance 有意义。
	MaintenanceAction string `json:"maintenance_action,omitempty"`
	SessionKey        string `json:"session_key,omitempty"` // 也是 repoint_session 的目标会话
	Confirm           bool   `json:"confirm,omitempty"`
	// TargetPath 只对 repoint_session 有意义：目标工作目录，留空表示项目主 checkout。
	// 路径合法性由 usecase 在 apply 阶段判定，决策落库时不做文件系统检查。
	TargetPath string `json:"target_path,omitempty"`
	// TaskName 只对 rename_task 有意义：首条留言的概括名（≤10 个显示单位）。
	TaskName string `json:"task_name,omitempty"`
	// Scope / WorkflowName / DerivedFrom 只对 save_workflow 有意义：目标是哪个
	// 目录条目、叫什么、从哪一版派生（派生只记录来源，不复制版本链）。
	Scope        string `json:"scope,omitempty"`
	WorkflowName string `json:"workflow_name,omitempty"`
	DerivedFrom  string `json:"derived_from,omitempty"`
	// BaseRevision 只对 save_workflow 的原地保存有意义：inspect_workflow 返回的
	// revision；apply 落待批准卡时核对它仍是当前版，批准时按它做目录 CAS。
	BaseRevision string `json:"base_revision,omitempty"`
	// Graph 只对 run_workflow / save_workflow 有意义：run_workflow 是当场起草的
	// 临时 workflow（项目级免批，不进目录）；save_workflow 是要固化的定义（落待批准卡）。
	// 与 WorkflowID / VersionID 互斥 —— 给了图就是这一次 Run 自己的快照，scope 由 apply 阶段按任务 root 填。
	Graph *WorkflowDefinition `json:"graph,omitempty"`
	// Patch 只对 patch_run 有意义：对当前 Run 快照的 typed patch。工具在当轮
	// 展开成完整节点并校验，apply 阶段直接落库（revision CAS + frozen 检查）。
	Patch  *WorkflowPatch `json:"patch,omitempty"`
	Reason string         `json:"reason,omitempty"`
	Mode   string         `json:"mode,omitempty"`
	// Summary 是 complete_task 写给用户看的结果一句话（≤500 字节）。
	Summary string `json:"summary,omitempty"`
	// Severity 只对 notify_user 有意义：这条提醒的紧急程度（info/warning/error）。
	// 决定任务详情里正文与胶囊的颜色；留空按 info 处理。
	Severity string `json:"severity,omitempty"`
	// Items 只对 record_acceptance 有意义：这一轮的验收项（≤8 条）。
	Items []AcceptanceItemInput `json:"items,omitempty"`
	// create_approval 的三个字段描述「要人批准什么」：动作、目标、执行参数。
	// omitempty 兼容存量决策 JSON。
	ApprovalAction       string         `json:"approval_action,omitempty"`
	ApprovalTarget       map[string]any `json:"approval_target,omitempty"`
	ApprovalPayload      map[string]any `json:"approval_payload,omitempty"`
	ApprovalPrecondition map[string]any `json:"approval_precondition,omitempty"`
}

// IsExecutionAction 报告动作是否会启动/继续一次执行。用于跨动作校验与
// shadow 的 agreement 比较。答复停住的节点会让它重跑，也算执行类动作。
func (a RouterAction) IsExecutionAction() bool {
	return a.Kind == RouterActionRunWorkflow || a.Kind == RouterActionMessageAgent || a.Kind == RouterActionAnswerWaiting
}

// routerActionKinds 把动作种类压成一行日志（say,deliver...）。只用于观测：
// 决策问题首先是「模型到底做了什么」，这比完整动作体省好几行日志。
func routerActionKinds(actions []RouterAction) string {
	if len(actions) == 0 {
		return "none"
	}
	kinds := make([]string, 0, len(actions))
	for _, action := range actions {
		kinds = append(kinds, string(action.Kind))
	}
	return strings.Join(kinds, ",")
}

type RouterDecisionStatus string

const (
	RouterDecisionShadow   RouterDecisionStatus = "shadow"
	RouterDecisionApplying RouterDecisionStatus = "applying"
	RouterDecisionApplied  RouterDecisionStatus = "applied"
	RouterDecisionRejected RouterDecisionStatus = "rejected"
	RouterDecisionFailed   RouterDecisionStatus = "failed"
	RouterDecisionFallback RouterDecisionStatus = "fallback"
	RouterDecisionSkipped  RouterDecisionStatus = "skipped"
	RouterDecisionBypassed RouterDecisionStatus = "bypassed"
)

const (
	RouterAgreementMatch    = "match"
	RouterAgreementMismatch = "mismatch"
	RouterAgreementUnknown  = "unknown"
	RouterAgreementNoRouter = "no_router"
)

type RouterDecision struct {
	ID                    string
	TaskID                string
	RootID                string
	Scope                 RouterScope
	OwnerID               string
	UserActivityID        string
	PlaceholderActivityID string
	// UserMessage 是新运行时随决策同行的用户留言载荷（来自 trigger.UserMessage）。
	// 不单独落列：持久形态在 brief_json 的 trigger 里；本字段只供本进程内
	// apply 与广播使用。
	UserMessage         *RouterUserMessage
	TriggerKind         RouterTriggerKind
	TriggerRef          string
	// HadToolCalls 只对 turn_settled 有意义：这一轮会话里真的跑过工具。
	// 结算总结的判据是「有真实执行结果」而不是「回合结算了」—— 每轮都会结算，
	// 全升就把纯闲聊顶成卡片结论。
	HadToolCalls     bool
	RouterSessionKey string
	TurnID           string
	BriefHash        string
	BriefJSON        string
	Actions          []RouterAction
	Status           RouterDecisionStatus
	AppliedSeq       int
	LegacyAction     *RouterLegacyAction
	Agreement        string
	Error            string
	LatencyMS        int
	PromptTokens     int
	CompletionTokens int
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ---- Agent 接口（由 api.AppContext 实现；kanban 不 import api） ----
// 其余 Agent/Tool/ModelPolicy 类型在 router_agent_types.go。

type RouterAgentRequest struct {
	RootID                string
	TaskID                string
	SessionKey            string
	Cwd                   string
	ConfigDir             string
	Agent                 string
	Model                 string
	Effort                string
	Prompt                string // brief JSON
	DeveloperInstructions string
	PromptHash            string
	Tools                 []RouterToolSpec
	ToolPolicy            RouterToolPolicy
	Timeout               time.Duration
	// ReadOnly 表示只读复核回合：适配层换只读工具集，不动 Router 会话绑定。
	ReadOnly bool
}
