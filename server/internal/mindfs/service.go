package mindfs

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/fs"
)

type RootProvider interface {
	GetRoot(rootID string) (fs.RootInfo, error)
	ListRoots() []fs.RootInfo
}

// workflowFinishLock 是一把带引用计数的 RunflowNode 收尾锁。
//
// 锁表不能只增不删（mindfs 是长期进程，每个 RunflowNode 留一个 mutex 会无限增长），
// 但也不能在仍有人持有/等待时直接删除条目：后来者会拿到另一把新 mutex，与旧锁
// 的持有者并发进入同一临界区。refs 同时覆盖持有者与等待者，归零才摘除。
type workflowFinishLock struct {
	mu   sync.Mutex
	refs int
}

type Service struct {
	dialogPilots sync.Map // pilotKey -> durable task lease, root ID -> injected test lease

	// ProjectTaskIntake is wired only for the primary account during assembly.
	ProjectTaskIntake    ProjectTaskIntake
	ProjectReviewAllowed func(RouterSelection) bool
	Roots                RootProvider
	Runner               Runner
	// WorkflowNodeRunnerPort 是 Workflow Agent 节点的执行端口（Task 2）。与
	// legacy Runner 并存：工作流节点只走这里，绝不合成 StageRun 双写。
	WorkflowNodeRunnerPort WorkflowNodeRunner
	// WorkflowCommentSenderPort sends queued comments to the bound session.
	WorkflowCommentSenderPort WorkflowCommentSender
	// WorkflowNodeCancellerPort cancels in-flight Agent turns with a bounded wait.
	WorkflowNodeCancellerPort WorkflowNodeCanceller
	// Workflows is the control-plane WorkflowStore (WP-05). Nil in legacy tests;
	// HTTP handlers reject with 503 when unavailable.
	Workflows *WorkflowStore
	// LocalWorkflows is the worker-local draft store (workflows.local.json).
	// It is data-plane state: never exported, replicated or captured.
	LocalWorkflows *WorkflowStore
	// MirrorWorkflows is the worker read-only copy of published workflows
	// (workflows.mirror.json). Also data-plane: never exported or replicated.
	MirrorWorkflows *WorkflowStore
	// WorkflowRemote pulls the controller catalog on demand (worker only).
	// Nil on controller/edge and when relay is not configured.
	WorkflowRemote *WorkflowRemotePuller
	// WriterGate 是 app 级共享的物理工作树写互斥（D15）。每账户的 Service 各有一个
	// 实例，但必须由 app 层注入**同一个** *WriterGate；为 nil 时写节点 fail closed。
	WriterGate *WriterGate
	// WorkerRevoker 在工作区装配时注入，覆盖运行期间新增的项目。逐根绑定优先。
	WorkerRevoker StopScopeWorkerRevoker
	// ProjectPeerStatusReader is an app-wired, read-only bridge for active project turns.
	projectPeerStatusReader ProjectPeerStatusReader
	workerResourceResolver  WorkerResourceResolver
	projectPeerWriter       ProjectPeerWriter
	// projectSessionReviewWriter 是 app 装配的审阅协作桥（api 实现校验与投递）。
	projectSessionReviewWriter ProjectSessionReviewWriter
	projectReviewPeerDelivery  func(context.Context, *ProjectContextTurn, ProjectSessionReview) string
	// parallelMainTree 控制「没有独立 worktree 的任务」是否共用主树并行写入。
	// nil = 默认开启（2026-11-17 用户决策：默认并行 + 总开关）。任务内仍串行；
	// 关闭后恢复全局独占，任何时刻只有一个任务能写同一物理树。
	parallelMainTree *bool
	// parallelBranches 控制同一轮 Run 内多个就绪的只读分支是否并发执行。
	// nil / false = 默认关闭：driver 一轮只推进一个节点。
	parallelBranches *bool
	// parallelBranchLimit 是同一批并发推进的只读分支上限。nil = 用默认值
	// （workflowParallelBranchLimit，当前 4）；显式设为 0 表示不额外限流，
	// 就绪前沿里所有只读分支同批并发。
	parallelBranchLimit *int

	mu                sync.Mutex
	stores            map[string]*TaskStore
	dialogGrant       *ProjectDialogReadGrant
	dialogGrantSource ProjectDialogReadGrantSource
	dialogWake        map[projectDialogLane]chan struct{}
	// taskFinish 标记「正在收尾 worktree」的任务：同一任务同一时刻只允许一个收尾，
	// 否则两条收尾会对着同一棵 worktree 一起 merge / remove。
	taskFinish map[string]*finishToken
	// workflowDrives is the per-task single-flight driver registry. Keyed by
	// rootID+"\x00"+taskID; one goroutine per task, duplicate triggers set
	// pending so the same driver re-reads state once more instead of starting a
	// second concurrent turn.
	workflowDrives        map[string]*workflowDrive
	recoveredLive         map[recoveredExecution]bool // mu 保护，true 表示正在核查
	workflowCancellers    map[string]WorkflowNodeCanceller
	workflowTerminators   map[string]WorkflowNodeTerminator
	workflowCancelTimeout time.Duration
	// activityTurns 跟踪 ActivityService 派发的异步回合。收尾时先等回合退出、
	// 再等 workflow driver，避免回合在临时库被删除后继续唤醒 driver。
	activityTurns sync.WaitGroup
	// summaryCompressor 是结算结果的压缩端口（任务 #87 第 2 条）。nil 时保持
	// 引擎挑出的原文；装配时由 api 层用 Router 的 agent/model 注入。
	summaryCompressor SummaryCompressor
	// sessionArchiver 是任务归档级联用的「只打标记」端口（#86）。nil 时只改
	// 任务自己的 archived_at，不动会话。
	sessionArchiver SessionArchiver
	// questionDeliverer 是 Router 代答 Node 提问的会话投递端口。
	questionDeliverer NodeQuestionDeliverer
	// sessionTurnCanceller 是「终止任务」用的会话打断端口：按 root + 会话 key
	// 取消此刻在跑的那一轮。nil（单测 / 老装配）时终止只结算回复行。
	sessionTurnCanceller func(ctx context.Context, rootID, sessionKey string) error
	// sessionMaintainer 是 Router 的无损会话维护端口；装配期由 api 层注入。
	sessionMaintainer ActivitySessionMaintainer
	// sessionRepointer 是 Router 的会话改目录端口；装配期由 app 层注入。
	sessionRepointer ActivitySessionRepointer
	// turnTerminations 是「这一轮是被用户终止的」共享登记簿。ActivityServiceForRoot
	// 每次现建实例，终止与回合收尾可能落在不同实例上，状态必须挂在这里。
	turnTerminations *TurnTerminations
	// inspectionDedupe 是「巡检零变化不重复出声」的共享登记簿（S5），共享理由
	// 与 turnTerminations 相同：每次 ActivityServiceForRoot 都是新实例。
	inspectionDedupe *InspectionDedupe
	// cardNotifier 是「把任务卡片推到外部通道」的端口（飞书等）。nil = 通道关闭，
	// 所有通知静默丢弃；通道失败只记日志，绝不改任务状态。
	cardNotifier CardNotifier
	// archiveSweepOnce 保证低频归档扫描在同一实例里只起一个 goroutine。
	archiveSweepOnce sync.Once
	// outOfBandSweepOnce 保证 OOB 回合恢复扫描（C2）只起一个 goroutine。
	outOfBandSweepOnce sync.Once
	// verifierWatchOnce 保证复核超时看门狗只起一个 goroutine。
	verifierWatchOnce sync.Once
	// turnWatermarkFlushOnce 保证会话水位兜底扫描只起一个 goroutine。
	turnWatermarkFlushOnce sync.Once
	// compressedReplies 记录「哪条回复的 summary 已经是压缩结果」，键为活动 id。
	// 见 service_activities_summary.go 的 compressedReply；只影响是否重复压缩。
	compressedReplies map[string]compressedReply
	// workflowFinishLocks 串行化「同一 RunflowNode 的终态收尾」与「操作员取消」。
	// 合并/关闭工作树是不可回滚的 git 副作用：如果取消在 merge 之后、CAS 之前
	// 赢下状态，就会得到「树已合并删除、行记 cancelled」的矛盾。锁只在进程内
	// 有效，跨进程语义本来就未宣称 durable。
	workflowFinishLocks map[string]*workflowFinishLock
	// turnWatermarks 是会话回合的输出水位（见 turn_watermark.go）：最后一次真的
	// 吐出内容帧的时刻。只在内存里，重启后一律「未知」。
	turnWatermarkMu sync.Mutex
	turnWatermarks  map[string]*turnWatermarkEntry
	// sessionFollowMu 保护下面两张逐会话标记（见 service_session_follow.go）：
	// answered = 本轮真的答过提问卡；outOfBand = 这一轮是用户在会话里自己推的。
	sessionFollowMu  sync.Mutex
	sessionAnswered  map[string]bool
	sessionOutOfBand map[string]bool
	// runflowSessionLocks 串行化「同一轮 Run 首次绑定共享会话」：并行分支
	// 同时起步时只能有一条会话被记成 Run 的会话，否则另一条立刻变成孤儿。
	runflowSessionLocks map[string]*workflowFinishLock
	// finishTurnDone 是「收尾回合跑完之后」的回调，由 api 层在装配时挂上。
	// 见 worktree_finish.go 的 notifyFinishTurnOutcome。
	finishTurnDone func(rootID, taskID string, succeeded bool)
	// worktreeSessionsMover 把任务相关会话搬回主 checkout，由 api 层在装配时挂上。
	//
	// 为什么是回调而不是 mindfs 自己搬：repoint 要 fork 转录、换 agent session id、
	// 依赖 session manager 与 harness adapter，那些都在 api/usecase 一层。mindfs 只认识
	// 「目录已经被拆了，该搬了」这个事实，具体怎么搬由装配方决定。
	//
	// nil 时（单测、未装配）跳过搬移：清场本身仍然成立。
	worktreeSessionsMover func(ctx context.Context, rootID, taskID, worktreePath string) (moved int, warnings []string)
	// sessionRunningProbe 报某个会话此刻是不是在回复中，由 api 层在装配时挂上
	// （StreamHub.IsSessionReplying）。
	//
	// 为什么以会话为准而不是 task.Status：任务可以长时间停在 waiting_user（等审核），
	// 那只是「等人」，不代表 agent 在动；反过来 agent 可能刚起、状态还没落库。会话是否
	// 在回复是唯一直接反映「agent 此刻在不在动」的信号 —— 收尾要拆掉 agent 的 cwd，
	// 判据错了就是把人家正在写的目录删了。
	//
	// nil 时（单测、老装配）回落到 task.Status / 段状态那套旧判据，行为与改造前一致。
	sessionRunningProbe func(sessionKey string) bool
	// sessionLiveProbe 是 sessionRunningProbe 的加宽版：除「是否在回复」外还给
	// 输出水位与最后一次事件的时刻，让 Router brief 能判断「还活着但没输出多久了」。
	// api 层用 StreamHub 的 pending 快照装配；nil 时 ExecutionProbe 只报未知。
	sessionLiveProbe func(sessionKey string) (SessionLiveState, bool)
	// foldUsage 读 live-compact 折叠账本，给完成记录附上这一轮 Run 的用量差分
	// （Task 13）。nil 表示「读不到」——完成记录的 usage 给 null，绝不写 0。
	foldUsage FoldUsageReader
	// activityBroadcaster 广播对话式活动流的生命周期事件（Task 7）。由 api 层在
	// 装配时注入（per-account StreamHub 适配器）；nil 时静默，单测与老装配不变。
	// ActivityServiceForRoot 每次新建的 ActivityService 都会带上它。
	activityBroadcaster ActivityBroadcaster
	// taskMessageBroadcaster 广播任务消息（message_queue 真值）的入队/取消；
	// 与 activityBroadcaster 同层装配，nil 时静默。
	taskMessageBroadcaster TaskMessageBroadcaster
	// workflowLLM 是 workflow 自动选择的语言模型客户端（推荐器）。nil 时推荐器
	// 退化为「第一个可用 workflow」；装配时由 api 层用 Router 的 agent/model 注入。
	workflowLLM LLMClient
	// autoFinishWorktree 控制任务进终态后是否自动起收尾回合。零值关，由装配按配置注入。
	autoFinishWorktree bool
	// routerConfig 是节点本地 Task Router 配置。零值/off 时 Router 完全不存在。
	routerConfig RouterConfig
	// routerAgent 由 api 层装配（AppContext 实现 mindfs.RouterAgent）；nil 时
	// Router 不可用，shadow 记录会落 fallback，旧路径照常执行。
	routerAgent RouterAgent
	// routers 按 root 缓存 RouterService。必须挂在长生命周期 Service 上，
	// 不能放在每次新建的 ActivityService 里，否则每回合都丢 lane。
	routers map[string]*RouterService
	// approvalCreator 是 L3 审批落库端口；nil 时 create_approval 显式失败。
	approvalCreator ApprovalCreator
	// approvalUser 提供审批类 pending_asks 的用户 ID（生产装配 RuntimeUserID）。
	// nil 时审批类待办落不了库 —— 显式失败，不静默归属到任何人。
	approvalUser func() string
	// routerBroadcaster 广播决策落库/状态变化；nil 时静默（单测/老装配）。
	routerBroadcaster RouterDecisionBroadcaster
	// routerTranscripts 是 Router 读会话转录的端口（router_read_node_session）。nil 时
	// 工具显式报错，不假装能读；装配期由 api 层用 session.Manager 注入。
	routerTranscripts    RouterTranscriptReader
	routerToolCallReplay RouterToolCallReplayReader
	// runResumerOverride 允许装配/测试替换「唤醒 Run」端口（S3 监管动作）。
	// nil 时 ActivityServiceForRoot 用 Service 自身（WakeRunflow）。
	runResumerOverride ActivityRunResumer
}

// finishToken 是一次收尾的锁凭证。见 acquireTaskFinish。
type finishToken struct{}

var ErrTaskFinishing = errors.New("该任务正在收尾 worktree，稍后再执行")

// ErrTaskSessionRunning 表示任务关联的会话此刻正在回复 —— 收尾必须等它停下。
// 导出是因为 api 层要按它区分「agent 在动，什么都不做只回一句」和「其它拒绝（409）」。
var ErrTaskSessionRunning = errors.New("任务关联的会话正在回复中，等它停下来再收尾")

// ErrFinishStageExists 表示任务已经在收尾流程里（流水上已有收尾段）。
// 导出供 api 层区分「已有收尾段 → 重跑那段继续收尾」和「其它拒绝」。
var ErrFinishStageExists = errors.New("该任务已在收尾流程中")

func NewService(roots RootProvider) *Service {
	return &Service{Roots: roots, stores: map[string]*TaskStore{}, taskFinish: map[string]*finishToken{}, workflowDrives: map[string]*workflowDrive{}, workflowTerminators: map[string]WorkflowNodeTerminator{}, workflowFinishLocks: map[string]*workflowFinishLock{}, runflowSessionLocks: map[string]*workflowFinishLock{}, workflowCancelTimeout: 10 * time.Second, compressedReplies: map[string]compressedReply{}, turnTerminations: newTurnTerminations(), inspectionDedupe: newInspectionDedupe()}
}

// lockWorkflowNodeFinish 取得某个 RunflowNode 的收尾锁。取消路径与合并收尾路径
// 必须共用它，才能在「agent 已返回、正在 merge」的窗口里不互相踩状态。
func (s *Service) lockWorkflowNodeFinish(runflowNodeID string) func() {
	if s == nil {
		return func() {}
	}
	runflowNodeID = strings.TrimSpace(runflowNodeID)
	if runflowNodeID == "" {
		return func() {}
	}
	s.mu.Lock()
	if s.workflowFinishLocks == nil {
		s.workflowFinishLocks = map[string]*workflowFinishLock{}
	}
	lock := s.workflowFinishLocks[runflowNodeID]
	if lock == nil {
		lock = &workflowFinishLock{}
		s.workflowFinishLocks[runflowNodeID] = lock
	}
	lock.refs++
	s.mu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		s.mu.Lock()
		lock.refs--
		if lock.refs == 0 && s.workflowFinishLocks[runflowNodeID] == lock {
			delete(s.workflowFinishLocks, runflowNodeID)
		}
		s.mu.Unlock()
	}
}

// lockRunflowSession 取得某一轮 Run 的「首次绑定共享会话」锁。与
// lockWorkflowNodeFinish 同一套引用计数语义：持锁期间完成「读 Run 会话 →
// 没有就建 → 写回 Run」这一整段，并行分支才不会各开一条会话。
func (s *Service) lockRunflowSession(runID string) func() {
	if s == nil {
		return func() {}
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return func() {}
	}
	s.mu.Lock()
	if s.runflowSessionLocks == nil {
		s.runflowSessionLocks = map[string]*workflowFinishLock{}
	}
	lock := s.runflowSessionLocks[runID]
	if lock == nil {
		lock = &workflowFinishLock{}
		s.runflowSessionLocks[runID] = lock
	}
	lock.refs++
	s.mu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		s.mu.Lock()
		lock.refs--
		if lock.refs == 0 && s.runflowSessionLocks[runID] == lock {
			delete(s.runflowSessionLocks, runID)
		}
		s.mu.Unlock()
	}
}

type CreateTaskInput struct {
	Wake   TaskWakeTarget `json:"-"` // 只由受管通道设置，不能由请求正文指定。
	RootID string
	Input  string // 首轮用户输入（同时落成第一条 user_message）
	Name   string // 可选：任务名；缺省时前端用默认名回退
	// Agent 是首条留言显式选择的 Agent；空值沿用主会话默认。
	Agent string
	// Model 是首条留言显式选择的模型；空值沿用执行 Agent 默认配置。
	Model string
	// Effort / FastService / Mode 是首条留言显式选择的执行档位；空值沿用默认。
	Effort             string
	FastService        string
	Mode               string
	CreateWorktree     bool
	WorktreeBranchMode string
	WorktreeBranch     string
	// StartImmediately 控制首条留言是否立刻执行。nil 视为 true（老调用方
	// 的「建完就开跑」行为保持不变）；false 时留言以 queued 状态落库，
	// 任务停在「待开始」，由 RunNow（立即执行）再派发。
	StartImmediately *bool
	// WorkflowChoice / WorkflowVersionID 是首条留言的工作流选择，语义与
	// POST /api/tasks/{id}/activities 的同名字段一致（普通建卡空串 = 单 Worker）。
	// 排队时一并落在留言行上，RunNow 派发按原选择执行。
	WorkflowChoice          string
	WorkflowVersionID       string
	ProjectWorkflowSnapshot *WorkflowVersion `json:"-"`
}

type MoveInput struct {
	RootID string
	TaskID string
	Reason string
}

func TaskSessionName(base string, taskNumber int) string {
	base = TrimTaskSessionNameSuffix(base, taskNumber)
	if taskNumber <= 0 {
		return base
	}
	number := "#" + strconv.Itoa(taskNumber)
	if base == "" {
		return number
	}
	return base + taskSessionNameSeparator + number
}

// TrimTaskSessionNameSuffix 剥掉尾部的 " / #N"，且只在 N 等于该任务自己的编号时才剥。
// 剥是为了让会话名回流成任务名时不带后缀（否则面板上两个 #编号 撞车）；
// 比对编号是为了不误伤「任务名本来就叫 foo / #3」这种真名。
func TrimTaskSessionNameSuffix(name string, taskNumber int) string {
	trimmed := strings.TrimSpace(name)
	if taskNumber <= 0 {
		return trimmed
	}
	marker := taskSessionNameSeparator + "#"
	idx := strings.LastIndex(trimmed, marker)
	if idx < 0 {
		return trimmed
	}
	n, err := strconv.Atoi(trimmed[idx+len(marker):])
	if err != nil || n != taskNumber {
		return trimmed
	}
	return strings.TrimSpace(trimmed[:idx])
}
