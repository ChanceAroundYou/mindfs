package mindfs

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"
)

const (
	RoleUser  = "user"
	RoleAgent = "agent"

	// 任务只有四个状态（docs/plans/2026-12-19 §3.1）：pending = 未启动或暂无
	// 正在推进的执行（started_at 非空即「待处理」）；running = 有实际执行中的工作；
	// success / cancelled = 终态。paused / waiting_user / fail / queued 已退役，
	// 只允许出现在历史迁移输入里（task_store_migrate.go 把它们确定性归一）。
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusSuccess   = "success"
	StatusCancelled = "cancelled"

	// 首次会话策略见 workflow_session_strategy.go：SessionStrategy 的取值与
	// 校验都在那里。任务本身不再有阶段，策略只由节点定义消费。
)

// Task 是看板上的一张卡。任务没有阶段：一次用户留言 = 一轮对话，
// 由 Router（ActivityService）决定这一轮跑工作流还是跑普通会话。
type Task struct {
	ProjectID      string           `json:"project_id,omitempty"`
	ProjectManaged bool             `json:"project_managed,omitempty"` // 仅展示调度归属，不表示执行权限。
	PendingAsks    []TaskPendingAsk `json:"pending_asks,omitempty"`
	ID             string           `json:"id"`
	TaskNumber     int              `json:"task_number"`
	RootID         string           `json:"root_id"`
	Name           string           `json:"name,omitempty"`
	// TaskTemplateID / TaskTemplateName 是**冻结列**：模板功能已下线（Phase 3），
	// 不再写入，也不再回查任何模板库；只为历史任务保留来源标签的只读展示。
	TaskTemplateID     string `json:"task_template_id,omitempty"`
	TaskTemplateName   string `json:"task_template_name,omitempty"`
	CreateWorktree     bool   `json:"create_worktree"`
	WorktreeBranchMode string `json:"worktree_branch_mode,omitempty"`
	WorktreeBranch     string `json:"worktree_branch,omitempty"`
	Status             string `json:"status"`
	// Derived from task_execution_engines for task-card routing decisions.
	ExecutionEngine   string `json:"execution_engine,omitempty"`
	RunflowID         string `json:"runflow_id,omitempty"`
	WorkflowRetryable bool   `json:"workflow_retryable,omitempty"`
	MainSessionKey    string `json:"main_session_key,omitempty"`
	// ResultSummary 是最近一轮结算后的可读结果（成功摘要是节点汇报，失败/等待
	// 是原因）。看板卡片用它回答「这个任务最后做到了什么」；没有它，卡片只剩
	// 第一条用户留言，任务列表看起来和对话开头毫无区别。
	ResultSummary string `json:"result_summary,omitempty"`
	// StartedAt 是任务第一次进入执行的时间；空值表示任务仍停在「未开始」。
	// 与 Status=pending 一起区分看板的未开始 / 待处理两列（Plan 15.1）。
	StartedAt string `json:"started_at,omitempty"`
	// LastError 是任务唯一错误字段（G-WTQ）：收尾失败、worktree 冲突、关联会话
	// 被删等任务级错误都落在这里，供卡片解释终态/待处理状态。旧的
	// aux_flags.session_error 已折叠进本字段，aux 徽标列整体退役 ——
	// 「等你回答」由 pending_asks 派生，plan/todo/task 徽标随列删除。
	LastError string `json:"last_error,omitempty"`
	// RouterAlert 是任务卡角标（W3-4）：Router 还没处理完的巡检/恢复事件。
	// 派生值，不落库 —— 由事件账本状态现算（见 task_router_alert.go），
	// 处理完自然消失。
	RouterAlert *TaskRouterAlert `json:"router_alert,omitempty"`
	// RouterAsk 是任务卡上的 Router 提问角标：Router 自己派发的 ask
	// （session_key 为空的 waiting_user 提问卡）。会话 worker 透传的 ask
	// 统一走 PendingAsks（G-WTQ），不再落 aux 徽标。派生值，不落库。
	RouterAsk *TaskRouterAsk `json:"router_ask,omitempty"`
	// LatestAttention 是该任务最新一条可见提醒（attention），severity 决定卡片
	// 着色。派生值，不落库；空 severity 由前端按 info 处理，兼容存量行。
	LatestAttention *TaskLatestAttention `json:"latest_attention,omitempty"`
	// PendingApproval 是该任务当前等待用户处理的审批/提问卡：工作流 human_gate
	// 的等待审批，或 Router 自己派发的提问。RouterAsk 的口径只认 type=question，
	// gate 是 type=human_gate —— 卡片需要两者合一才知道「这张卡在等你动手」。
	// 派生值，不落库；会话 worker 透传的 ask 统一走 PendingAsks（G-WTQ）。
	PendingApproval *TaskPendingApproval `json:"pending_approval,omitempty"`
	WorktreeRootID  string               `json:"worktree_root_id,omitempty"`
	WorktreePath    string               `json:"worktree_path,omitempty"`
	// WorktreeBuilt 报告这个任务**曾经建出过一个 worktree**。
	//
	// 为什么要有它：WorktreePath 为空有两种相反的含义 ——
	// 「还没建」（首段还是 user 段）和「建过、记录被清掉了」。而客户端只看到
	// 「路径为空」，没有别的列能把这两种分开，于是会把「目录还在被人用」的情况
	// 显示成「已收尾」。2026-10-01 实测就是这个：repoint 顺手清了任务的归属，
	// 一个仍在使用的 worktree 被标成活已经并回主干。
	//
	// 清归属时**不**清这一列（见 TaskStore.ClearWorktreeRefs）：拆掉目录不等于
	// 没建过。存量数据默认 false —— 判据宁保守，也不要把没证据的任务说成收过尾。
	WorktreeBuilt bool      `json:"worktree_built"`
	Labels        []string  `json:"labels"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	CompletedAt   string    `json:"completed_at,omitempty"`
	// ArchivedAt 非空 = 已归档。归档只是任务自己的标记：卡片从工作台隐藏、留在
	// 看板「已结束 → 归档」子组；级联到相关会话时同样只打标记，绝不删后代会话。
	// 取消归档只清这一列，不会反过来解开会话的归档标记。
	ArchivedAt string `json:"archived_at,omitempty"`
	// WorktreeMissing 是**派生**字段，不落库：序列化时按 WorktreePath 此刻是否还是
	// 目录算出来。worktree 目录会事后被删（DELETE /api/git/worktrees、
	// wt-finish.sh cleanup、手工 rm），而 WorktreePath 全仓只有 ensureTaskWorktree
	// 一处写入、没人负责清 —— 派生比存字段可靠，重建后自动转回 false，不需要迁移。
	//
	// 刻意不落库还有个理由：finishTask 保留 worktree_path 是刻意的（任务收尾不该
	// 依赖 worktree 还在），终态任务带着失效路径是正常状态，客户端需要知道自己
	// 「这个路径已经不能用了」。
	WorktreeMissing bool `json:"worktree_missing"`
}

// WorktreeMissingNow 报告任务记录的 worktree 路径此刻是否还能当 agent cwd 用。
//
// 派生值，不落库：worktree 目录会事后被删（DELETE /api/git/worktrees、
// wt-finish.sh cleanup、手工 rm），而 WorktreePath 全仓只有 ensureTaskWorktree
// 一处写入、没人负责清。重建后自动转回 false，不需要数据迁移。
//
// 「路径为空」不算失效：worktree 是执行到 agent 段时才建的，任务刚建出来、
// 或者首段还是 user 段时路径本来就该是空的，那不是失效，是还没建。
func (t Task) WorktreeMissingNow() bool {
	if !t.CreateWorktree {
		return false
	}
	if strings.TrimSpace(t.WorktreePath) == "" {
		return false
	}
	return !worktreeDirUsable(t.WorktreePath)
}

// worktreeDirUsable 报告一个路径此刻是否还能当 agent 的 cwd 用。
//
// 为什么要 stat 而不是看字段非空：WorktreePath 全仓只有 ensureTaskWorktree 一处写入，
// 而目录可能事后被 DELETE /api/git/worktrees、wt-finish.sh cleanup 或用户手工删掉，
// 没有任何代码清这个字段。拿「非空」当「存在」会让失效路径一路流到 agent 启动，
// 用户看到的是 chdir 报错而不是「worktree 被删了」。
//
// 非目录（文件 / 符号链接指到文件）同样判为不可用：cwd 必须是目录。
func worktreeDirUsable(path string) bool {
	p := strings.TrimSpace(path)
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// PublicState 是读取侧的防御性归一：库内行在 NewTaskStore 打开时已被
// migrate() 归一到四态，这里只兜底混版本写入或尚未迁移的行，不改变调度器快照。
// 历史状态只能以字面量出现（迁移与兼容输入），不得再作为常量引用。
func (t Task) PublicState() Task {
	switch t.Status {
	case "paused", "waiting_user", "queued":
		t.Status = StatusPending
		// 旧记录没有启动时间时沿用迁移演练的估算规则，避免被当作新任务。
		if t.StartedAt == "" && !t.CreatedAt.IsZero() {
			t.StartedAt = t.CreatedAt.UTC().Format(time.RFC3339Nano)
		}
	case "fail", "failed":
		t.Status = StatusCancelled
		if t.LastError == "" {
			t.LastError = t.ResultSummary
		}
	}
	return t
}

// MarshalJSON 在标准字段之外补上派生的 worktree_missing。
//
// 走这条路而不是在每个 handler 里手工加字段：Task 从不被整体序列化进 SQLite
// （task_store.go 是逐字段写列的），所以自定义 marshal 不会影响持久化；
// 而任务响应的出口很多（详情 / 列表 / overview / WS 广播 / 各动词回包），
// 逐个加必然漏。
func (t Task) MarshalJSON() ([]byte, error) {
	type alias Task // 去掉方法，避免无限递归
	out := alias(t.PublicState())
	out.WorktreeMissing = t.WorktreeMissingNow()
	return json.Marshal(out)
}

type TaskEvent struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	Type      string    `json:"type"`
	Payload   string    `json:"payload_json,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// 任务事件类型（G-WTQ runtime5）：task_activities 退役后的结构化系统通知。
const (
	// TaskEventCompletionNotice 是完成链路的系统通知（受理复核、复核不可用、
	// 已收尾、补做额度用尽需要用户裁决等）；载荷带 notice_id/body/severity。
	TaskEventCompletionNotice = "completion_notice"
	// TaskEventQuotaHold 是 workflow 重试额度挂起的结构化通知；载荷带
	// notice_id/body/severity。
	TaskEventQuotaHold = "workflow_quota_hold"
	// TaskEventRouterNote 是 Router 动作与系统诊断的用户可见说明（升级、暂停、
	// 取消、打断、节点管理、被拒回合、回合超时/失败等）；载荷带
	// notice_id/body/severity/class，确定性事件 ID 去重（AddEventOnce）。
	TaskEventRouterNote = "router_note"
	// TaskEventCommentAttention 是留言投递失败/阻塞的用户可见说明（G-WTQ 退役：
	// 不再落 task_activities 活动行）；载荷带 body/node_run_id，确定性事件 ID
	// 去重（AddEventOnce），重复 reconcile 不会重复出卡。
	TaskEventCommentAttention = "comment_attention"
)

type TaskDetail struct {
	Dispatch map[string]any `json:"dispatch,omitempty"` // Managed read only.
	// Set only on creation. A retained card is not a launch receipt.
	ProjectHandoffPending bool        `json:"project_handoff_pending,omitempty"`
	DispatchError         string      `json:"dispatch_error,omitempty"`
	Task                  Task        `json:"task"`
	Events                []TaskEvent `json:"events"`
}

type WorktreeInfo struct {
	RootID string
	Path   string
}

// TaskActivity / ContinueRequest —— WP-01 留言板后端（spec 2026-11-09）。
//
// TaskActivity 是任务对话时间线的一条 typed 记录；ContinueRequest 是每条留言
// 触发的幂等执行请求。
const (
	ActivityTypeUserComment = "user_comment"
	ActivityTypeAgentReply  = "agent_reply"
	ActivityTypeSystemEvent = "system_event"
	ActivityTypeAttention   = "attention"
	// ActivityTypeUserMessage 是对话式模型（Phase 2）的用户留言类型。
	// 存量 user_comment 行仍原样保留，读取端必须同时接受两者。
	ActivityTypeUserMessage = "user_message"
	// ActivityTypeQuestion 是任务对话里的 Agent 提问卡（ask_user）。
	// PayloadJSON 存 questions/agent；ToolUseID 关联会话里的同一条 tool call，
	// 回答时两处必须同步。
	ActivityTypeQuestion = "question"
	// ActivityTypeUserAnswer 是用户回答提问卡后落在任务对话里的用户行（W4）。
	// 它让 Router 看得见「用户答了什么、会话因此继续」；不占用户留言的 3 回合预算
	// 之外的任何配额 —— 预算按留言活动各自计算，这条只是新的一条用户活动。
	ActivityTypeUserAnswer = "user_answer"
	// ActivityTypeHumanGate 是 HumanGate 的审批卡。PayloadJSON 存
	// prompt/graph_node_id/node_name/node_id；卡片本身就是审批入口，普通留言不能批准。
	ActivityTypeHumanGate = "human_gate"
)

// 提醒（attention）的可见层级（S3 安静默认）。class 只决定这条提醒出现在哪里，
// 不参与任何调度判断；空串按 needs_you 处理，保证存量行行为不变。
const (
	// ActivityClassNeedsYou 需要用户动作：人工门、审批、真正 blocked、
	// 完成证据只差人确认。任务卡角标只取这一层。
	ActivityClassNeedsYou = "needs_you"
	// ActivityClassDiagnostic 系统自愈过程（补做轮、复核结论、重试、额度等待、
	// 节点路线调整、动作被拒）。详情页折叠进「诊断」，不标红、不出卡片。
	ActivityClassDiagnostic = "diagnostic"
	// ActivityClassProgress 进度回执，默认不进入对话流。
	ActivityClassProgress = "progress"
)

// 对话式 Activity 的执行状态（spec 2026-11-12 §3.1.1）。
// 用户留言与系统事件没有状态，字段留空。
const (
	ActivityStatusPending   = "pending"
	ActivityStatusRunning   = "running"
	ActivityStatusCompleted = "completed"
	ActivityStatusFailed    = "failed"
	ActivityStatusCancelled = "cancelled"
	// ActivityStatusWaitingUser 表示这一轮回复停在需要用户处理的地方
	// （HumanGate、条件/输出无法判定）。它是「这一轮还没结束」，与 failed 不同：
	// 用户批准/补充后同一个 Run 会继续，最终仍会落到 completed/failed。
	ActivityStatusWaitingUser = "waiting_user"
	// ActivityStatusQueued 只属于**用户留言**：新建任务时勾掉「立即执行」，
	// 首条留言先排队，等用户点「立即执行」（RunNow）再交给 Router。
	// Agent 回复不会使用这个状态。
	ActivityStatusQueued = "queued"
)

// attention 消息的紧急程度，只决定前端正文与类型胶囊用哪一档颜色。
//
// 取值沿用前端 ErrorSeverity 的 info/warning/error，不再造第二套词汇；不设 fatal ——
// 消息是给人看的提示，不存在「进程无法继续」这一级。空串等价 info，存量行不迁移。
// 只有 attention 写这一列；其他活动类型留空。
const (
	ActivitySeverityInfo    = "info"
	ActivitySeverityWarning = "warning"
	ActivitySeverityError   = "error"
)

const (
	CommentWorkflowChoiceSpecified = "specified"
	CommentWorkflowChoiceDisabled  = "disabled"
	CommentWorkflowChoiceEmpty     = "empty"
)

const (
	ContinueRequestQueued   = "queued"
	ContinueRequestBlocked  = "blocked"
	ContinueRequestConsumed = "consumed"
	// ContinueRequestNeedsUser：留言绑定的节点失败/取消，留言没送达但也没有
	// 被吞掉。卡片会提示用户；重试该节点时重新绑到新尝试，成功后再投递。
	ContinueRequestNeedsUser = "needs_user"
	// ContinueRequestPendingPhase：留言到达时该任务已绑定 Runflow，但当前
	// 没有任何活动的 Agent RunflowNode。D3 规定这种留言开启新的执行阶段；新阶段的
	// 触发不在 comment binding 这一包里实现，所以先显式停在 pending_phase，
	// 绝不自动改投到之后启动的节点。
	ContinueRequestPendingPhase = "pending_phase"
	// ContinueRequestDeliveryFailed：续聊发送明确失败。保留原留言，不自动重放。
	ContinueRequestDeliveryFailed = "delivery_failed"
	// ContinueRequestWithdrawn：留言在投递之前被撤回（用户或 Router）。它不进
	// 投递队列、也不再算 pending；行留着，谁撤的与为什么都看得见。
	ContinueRequestWithdrawn = "withdrawn"
)

// 留言在 message_queue 之外还需要表达的两类事实（G-WTQ 之后不再有 outbox 投影）：
// steer 的在途/确认态，以及启动恢复后不可判定投递结果的留痕。它们都不是队列里
// 的持久状态 —— steer 一旦发出或确认就把队列行删掉，unknown 落在 state 上。
const (
	CommentStatusSteerSent      = "steer_sent"
	CommentStatusSteerConfirmed = "steer_confirmed"
	CommentStatusUnknown        = "unknown"
)

type TaskActivity struct {
	ID                string `json:"id"`
	TaskID            string `json:"task_id"`
	RootID            string `json:"root_id,omitempty"`
	Type              string `json:"type"`
	Author            string `json:"author"`
	Role              string `json:"role"`
	Body              string `json:"body"`
	WorkflowChoice    string `json:"workflow_choice"`
	WorkflowVersionID string `json:"workflow_version_id,omitempty"`
	// RunID/RunflowNodeID 关联 workflow 运行证据；legacy 留言与 WP-03 行保持空串。
	// 线上字段名即 runflow_id / node_id（Node 实例身份），DB 列名沿用旧名不动。
	RunID         string `json:"runflow_id,omitempty"`
	RunflowNodeID string `json:"node_id,omitempty"`
	// 对话式模型（Phase 2）字段。用户留言/系统事件不写 Status/Summary。
	Status  string `json:"status,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Severity 是提醒（attention）的紧急程度（info/warning/error），空串等价 info。
	// 只影响前端着色，不参与任何调度判断。
	Severity string `json:"severity,omitempty"`
	// Class 是提醒的可见层级（needs_you/diagnostic/progress），空串等价 needs_you。
	// 只影响投影与折叠，不参与任何调度判断。
	Class      string `json:"class,omitempty"`
	SessionKey string `json:"session_key,omitempty"`
	// PayloadJSON 是 question/human_gate 卡的结构化内容；ToolUseID 关联会话
	// 里的 ask_user tool call。普通消息保持空串。
	PayloadJSON string `json:"payload_json,omitempty"`
	ToolUseID   string `json:"tool_use_id,omitempty"`
	// Router（Plan 2026-11-14）字段。ReplyToID 把回复绑定到触发它的留言；
	// RouterDecisionID 绑定产生该活动的决策；Purpose 区分 chat/progress/reply/result；
	// Ordinal 保证同一回合多条回复的稳定顺序；Hidden 供内部/审计行使用，
	// 不进入用户可见活动流。
	ReplyToID        string    `json:"reply_to_id,omitempty"`
	RouterDecisionID string    `json:"router_decision_id,omitempty"`
	Purpose          string    `json:"purpose,omitempty"`
	Ordinal          int       `json:"ordinal,omitempty"`
	Hidden           bool      `json:"hidden,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
	// CompletedAt 是终态时刻（completed/failed/cancelled），也是已完成回复的
	// 唯一排序键。摘要/正文的后续更新只推进 UpdatedAt，不能移动活动位置。
	CompletedAt time.Time `json:"completed_at,omitempty"`
}

type ContinueRequest struct {
	RequestID string `json:"request_id"`
	TaskID    string `json:"task_id"`
	CommentID string `json:"comment_id"`
	Status    string `json:"status"`
	// RunflowNodeID/SessionKey 是留言提交时绑定的活动 Agent RunflowNode（D3）。
	// 多分支活动期间为空，收束为唯一活动节点后再补写；绑定后不可变。
	// 线上字段名是 node_id（Node 实例身份）；DB 列名沿用 node_run_id。
	RunflowNodeID string    `json:"node_id,omitempty"`
	SessionKey    string    `json:"session_key,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type PostCommentInput struct {
	TaskID            string
	CommentID         string
	Author            string
	Role              string
	Body              string
	Type              string
	WorkflowChoice    string
	WorkflowVersionID string
	// ExpectedRunflowNodeID 是用户显式选择的目标活动 Agent RunflowNode（D3 的
	// 「多个活动时提示用户选择」分支）。留空则按当前活动节点数自动判定；
	// 非空时必须恰好指向当前 run 的活动 Agent RunflowNode，否则拒绝而不降级。
	ExpectedRunflowNodeID string
}

type Runner interface {
	CreateTaskWorktree(ctx context.Context, rootID, name, branchMode, branch string) (WorktreeInfo, error)
	TaskUpdated(rootID string, detail TaskDetail)
}

// WorktreeBaseRunner 是 Runner 的可选扩展：新分支不从主 checkout HEAD 切，而是
// 从 baseBranch 的 tip 切。工作流节点的独立树靠它接上 Run 的集成分支（任务树）。
// 单独成接口而不是并进 Runner：老适配器/测试桩不实现时仍能退回头建树，宁可基线
// 偏旧也不静默不建树。
type WorktreeBaseRunner interface {
	CreateTaskWorktreeFrom(ctx context.Context, rootID, name, branchMode, branch, baseBranch string) (WorktreeInfo, error)
}

// ── WP-04 多 worktree 注册表 ─────────────────────────────────────────────
//
// Task→多 worktree：每个 entry 归属一个 RunflowNode（node_id 为空表示任务主
// worktree；DB 列仍是 task_worktrees.node_run_id），生命周期由 state 表达。tasks 表上的
// 单 worktree 列（WorktreePath/WorktreeRootID/WorktreeBuilt）保持为「主 worktree」
// （ensureTaskWorktree 第一次建/认领的那棵），registry 是超集：所有 worktree 都在
// task_worktrees 里，主 worktree 在两处都有记录。兼容要求：存量单 worktree 任务
// 在 registry 为空时行为与今日完全一致（FinishTaskWorktree 等只看 tasks 列）。
const (
	WorktreeStateActive    = "active"
	WorktreeStateMerged    = "merged"
	WorktreeStateClosed    = "closed"
	WorktreeStateNeedsUser = "needs_user"
)

// ActivityTypeMergeConflict 是多 worktree 自动合并撞上冲突时落的 activity 类型
// （WP-01 的 task_activities 表）。合并冲突 = needs-user：两个分支都保留，不自动
// 解、不 stash、不覆盖用户改动。
const ActivityTypeMergeConflict = "merge_conflict"

// WorktreeEntry 是一行 task_worktrees：一个 task 拥有的一棵 worktree。
type WorktreeEntry struct {
	TaskID         string    `json:"task_id"`
	WorktreeID     string    `json:"worktree_id"`
	Branch         string    `json:"branch"`
	Path           string    `json:"path"`
	RootID         string    `json:"root_id"`
	RunflowNodeID  string    `json:"node_id,omitempty"`
	State          string    `json:"state"`
	MergedCommit   string    `json:"merged_commit,omitempty"`
	ConflictFiles  []string  `json:"conflict_files,omitempty"`
	ConflictOutput string    `json:"conflict_output,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}
