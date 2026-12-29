package usecase

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

type ClientContext struct {
	CurrentRoot   string     `json:"current_root"`
	PluginCatalog string     `json:"plugin_catalog,omitempty"`
	Selection     *Selection `json:"selection,omitempty"`
}

type Selection struct {
	FilePath  string `json:"file_path"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	Text      string `json:"text,omitempty"`
}

type ListSessionsInput struct {
	RootID          string
	BeforeTime      time.Time
	AfterTime       time.Time
	Limit           int
	TopLevelOnly    bool
	IncludeChildren bool
	// ArchivedOnly = 只列已归档（归档区）。默认 false = 排除已归档（主面板）。
	ArchivedOnly bool
}

type ListSessionsOutput struct {
	Sessions []*session.Session
	// 置顶（pinned_items / pinned_keys）**不在这里**：权威是主节点的置顶表，
	// 由 api 层按项目取（http_pins.go 的 pinnedSessionsForRoot）。放这里就得让
	// 本机会话库再算一遍，等于把退役的 pinned_at 复活。
	TotalCount int
}

type SessionRootGroup struct {
	RootID            string
	RootName          string
	LatestSessionTime time.Time
	Sessions          []*session.Session
	TotalCount        int
}

type ListMultiRootSessionsInput struct {
	// LimitPerRoot <= 0 表示不限制；侧栏默认全量，快捷切换可显式传 3。
	LimitPerRoot int
}

type ListMultiRootSessionsOutput struct {
	Groups []SessionRootGroup
}

type ListChildSessionsInput struct {
	RootID           string
	ParentSessionKey string
	BeforeTime       time.Time
	Limit            int
}

type SearchSessionsInput struct {
	RootID    string
	Query     string
	Limit     int
	MultiRoot bool
}

type SearchSessionsOutput struct {
	Items []SessionSearchHit
}

type SessionSearchHit struct {
	RootID           string     `json:"root_id,omitempty"`
	Key              string     `json:"key"`
	Type             string     `json:"type"`
	ParentSessionKey string     `json:"parent_session_key,omitempty"`
	ParentToolCallID string     `json:"parent_tool_call_id,omitempty"`
	Agent            string     `json:"agent,omitempty"`
	Model            string     `json:"model,omitempty"`
	Shell            string     `json:"shell,omitempty"`
	Name             string     `json:"name"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	ClosedAt         *time.Time `json:"closed_at,omitempty"`
	MatchType        string     `json:"match_type"`
	MatchScore       int        `json:"match_score"`
	Seq              int        `json:"seq"`
	Snippet          string     `json:"snippet,omitempty"`
}

type BuildPromptInput struct {
	RouterTurnEnvelope            string
	TurnScopedTools               bool
	Session                       *session.Session
	Manager                       *session.Manager
	Agent                         string
	Message                       string
	ClientContext                 ClientContext
	AgentCtxSeq                   *int
	IsInitial                     bool
	IncludeReplyTipsInUserMessage bool
	// LinesBeforeThisTurn 是「本轮 user 行写入之前」的会话行数。本轮 user 行在
	// SendMessage 起手就已落盘（见 persistUserTurnExchange），所以 Session.Exchanges
	// 里已经包含它；切 agent 提示要读的「上一轮之后还剩几行」必须用写入前的计数，
	// 否则会把本轮自己的 user 行当成「需要回读的历史」。
	//
	// 必须是 *int 而不是 int：会话首轮的真实值**恰好也是 0**，用零值当「没传」的哨兵
	// 会让首轮回退到 len(Session.Exchanges)=1，于是 delta=1>0 —— 全新会话的第一轮就被
	// 告知「本会话从别处迁移而来，去读你自己的历史文件」，读到的是刚收到的那条消息。
	// 语义与同结构体的 AgentCtxSeq 一致，nil 即「没传」。
	LinesBeforeThisTurn *int
	// JustCompacted 标记上一轮以压缩收尾，本轮从摘要上下文继续。ACP 这类没有
	// developer instructions 通道的 harness 需要在 prompt 里重新拿到运行时身份。
	JustCompacted bool
	// RuntimeInUserPrompt 由 session_send 按协议设置：不支持 developer
	// instructions 的 agent（ACP）走 user prompt。SDK 恢复旧线程时仅在身份刷新当轮补发。
	RuntimeInUserPrompt bool
	// RuntimeTokenRefreshed 标记本轮需补发运行时身份。原生线程恢复、压缩、
	// 模型切换或投递失败均可触发，签发令牌本身不能证明投递成功。
	RuntimeTokenRefreshed bool
	// Sender 是跨节点 agent 互聊的来源信封（CUSTOM(M2)）；人类 UI 消息为 nil。
	// 非 nil 时 prompt 以 `[AGENT_MESSAGE from=...]` 前缀标注来源。
	Sender *session.ExchangeSender
}

type SendMessageInput struct {
	RootID          string
	RuntimeRootPath string
	Router          interface {
		RecordRouterToolStep(context.Context, string, string, string, string, int, string) error
		RecordRouterFileStep(context.Context, string, string, string, string, int, string) error
	}
	Key           string
	Agent         string
	Model         string
	Mode          string
	Effort        string
	FastService   string
	PlanMode      *bool
	Shell         string
	TerminalCols  int
	Content       string
	UserTimestamp time.Time
	ClientCtx     ClientContext
	// DeliveryID 是跨重试稳定的投递身份；非空时同一会话只接受并执行一次。
	// 空值保持普通会话每次发送都起回合的行为。
	DeliveryID string
	// TurnOwner 标记这一轮属于谁（workflow 节点 = RunflowNode ID，用户直聊留空）。
	// 共享会话上取消按 owner 钉住：见 CancelSessionTurnInput.TargetOwner。
	TurnOwner           string
	OnStart             func(MessageStart)
	OnUpdate            func(agenttypes.Event)
	OnTailCommit        func(seq int, turnID string, at time.Time)
	OnSubSessionCreated func(*session.Session)
	OnSubSessionUpdate  func(sessionKey string, update agenttypes.Event)
	// OnSubAgentAttached / OnSubAgentTurnFinished 是子会话回合身份的收发两端，由
	// attach() 与 close() 配对调用。详见 subagentSessionInput 上的同名字段。
	OnSubAgentAttached     func(child *session.Session, turnID string)
	OnSubAgentTurnFinished func(sessionKey, turnID string)
	// Router 会话专用（TypeRouter）。普通会话全部留空：
	// DeveloperInstructions 每轮都要带（resume 也带），ConfigDir 隔离用户配置，
	// Tools/ToolPolicy 是进程内 MCP 与 deny-by-default 闸门。
	DeveloperInstructions string
	// RouterTurnEnvelope 只传给项目回合的模型，用户历史仍使用 Content。
	RouterTurnEnvelope string
	// TurnScopedTools 表示 MCP 回调只能用于本轮，禁止把它缓存到下一轮。
	TurnScopedTools bool
	ConfigDir       string
	Tools           []agenttypes.ToolSpec
	ToolPolicy      *agenttypes.ToolPolicy
	// hygieneCompact 标记手动或已溢出后的压缩回合，避免递归恢复。
	hygieneCompact bool
	// OverflowResume 标记这是「上下文溢出、压缩成功后自动重发」的回合（G-QT）。
	// 它不再排压缩、不再登记重发 —— 一次为限；也不会清掉待办。
	OverflowResume bool
	// ReuseUserTurn 非空时复用已落盘的用户回合：不写新的 user 行，块流与前端气泡
	// 都只有一份。只有 OverflowResume 回合会设置。
	ReuseUserTurn *UserTurnIdentity
	// onCompactSeen 在本回合观察到 harness 压缩时回调一次。自动触发用它区分
	// 「压缩真的发生了」与「命令被当普通消息发出去了」——后者必须按失败处理，
	// 否则会每轮重发。
	onCompactSeen func()
	// Sender 是跨节点 agent 互聊的来源信封（CUSTOM(M2)）；人类 UI 为 nil。
	// 非 nil 时落盘到 user exchange、以 `[AGENT_MESSAGE from=...]` 前缀进入 prompt，
	// 并把 InboundHopDepth 绑定到本会话活跃回合用于出站防环。
	Sender *session.ExchangeSender
	// OnComplete 在本回合落盘后（成功、失败、取消都算）回调一次，供 waiter 收口。
	OnComplete func(MessageComplete)
}

// MessageComplete 是回合落盘后的收口快照（CUSTOM(M2)）。waiter 用它判断
// completed/failed/cancelled 并取回最终正文。
type MessageComplete struct {
	AgentExchangeSeq int
	ReplyText        string
	Err              error
	Cancelled        bool
	// ModelReport is the harness's own account of the turn's models, when the
	// session implements agenttypes.ModelReporter. One-shot dispatch uses it to
	// restore the legacy receipt (selected vs. reported, gateway_alias).
	ModelReport agenttypes.ModelReport
}

type MessageStart struct {
	Model            string
	ModelDisplayName string
	Mode             string
	Effort           string
	FastService      string
	// MindFSID is the canonical identity returned by the persisted user row.
	// Stream pending state must carry this value, not independently mint one.
	MindFSID string
	// UserExchangeSeq 是本轮用户消息**已落盘**的 seq（user 行在回合开始前就写入了，
	// 见 persistUserTurnExchange），不是「即将获得」的预测值。仅用于下发给客户端做本地
	// 乐观条目的收敛；0 表示未知（写入失败或会话里没有可落地的行），此时不要下发。
	//
	// 为什么必须是真值：客户端据此认定该行已持久化，于是 overlay 的
	// 「seq<=latestSeq 即让位给窗口」规则不再保留它。若这里给的是预测值，窗口
	// maxSeq 会在整轮执行期间都看不到它 —— 用户自己的消息就会从列表里消失，
	// 且点同步也刷不回来（2026-09-28 实测）。
	UserExchangeSeq int
}

func applyMessageRuntimeDefaultsFromStatus(
	in *SendMessageInput,
	status agent.Status,
	statusOK bool,
) {
	if in == nil || strings.TrimSpace(in.Model) != "" {
		return
	}
	in.Model = ""
	in.Effort = strings.TrimSpace(in.Effort)
	in.FastService = strings.TrimSpace(in.FastService)
	if !statusOK {
		return
	}
	in.Model = strings.TrimSpace(status.DefaultModelID)
	if in.Model == "" {
		in.Model = strings.TrimSpace(status.CurrentModelID)
	}
	if in.Effort == "" {
		in.Effort = strings.TrimSpace(status.DefaultEffort)
	}
	if in.FastService == "" {
		in.FastService = strings.TrimSpace(status.DefaultFastService)
	}
}

func (s *Service) applyMessageRuntimeDefaults(in *SendMessageInput) {
	if in == nil {
		return
	}
	// 模型来源有显式、探测器、偏好三条，归一放在唯一出口做一次，
	// 下面各分支就不用各自处理。
	defer func() { in.Model = normalizeAgentModel(in.Agent, in.Model) }()
	if strings.TrimSpace(in.Model) != "" {
		return
	}
	if s == nil || s.Registry == nil || s.Registry.GetProber() == nil {
		applyMessageRuntimeDefaultsFromStatus(in, agent.Status{}, false)
		return
	}
	status, ok := s.Registry.GetProber().GetStatus(strings.TrimSpace(in.Agent))
	if ok {
		if prefs := s.Registry.GetPreferences(); prefs != nil {
			status = prefs.ApplyAgentDefaults([]agent.Status{status})[0]
		}
	}
	applyMessageRuntimeDefaultsFromStatus(in, status, ok)
}

// ResolveSteerDefaults uses the normal send preferences without changing the
// queued request. If it falls back to a new turn, that turn resolves its own defaults.
func (s *Service) ResolveSteerDefaults(in SendMessageInput) SendMessageInput {
	s.applyMessageRuntimeDefaults(&in)
	return in
}

func sendMessageUserTimestamp(in SendMessageInput, fallback time.Time) time.Time {
	if !in.UserTimestamp.IsZero() {
		return in.UserTimestamp.UTC()
	}
	if fallback.IsZero() {
		return time.Now().UTC()
	}
	return fallback.UTC()
}

type AnswerQuestionInput struct {
	RootID     string
	SessionKey string
	Agent      string
	ToolUseID  string
	Answers    map[string]string
}

type CancelSessionTurnInput struct {
	RootID string
	Key    string

	// TargetTurnID / TargetPinned 描述调用方「点下取消那一刻」在跑的是哪一轮。
	//
	// 取消的落地晚于它的决定：请求从用户点到执行可能隔几百毫秒（ws.go 怕阻塞读循环
	// 用 goroutine 派发），这期间同一会话完全可能已经开了新一轮。实测 2026-10-02：
	// 用户在空闲会话上点停止，几百毫秒后又发了一条消息，那一轮刚 send.begin 就被这个
	// 迟到的取消掐掉 —— dsh 表现为「733ms 就完成了，什么都没吐」。
	//
	//	TargetPinned=false            服务端自己发起的取消（如「立即发送」挤掉当前轮），
	//	                              不校验，作用于此刻活跃的那一轮。
	//	TargetPinned=true, ID=非 0    只作用于 id 相同的那一轮；对不上就丢弃。
	//	TargetPinned=true, ID=0       决定取消时根本没有在跑的一轮 → 直接丢弃，
	//	                              不能落到之后起来的新轮上。
	TargetTurnID uint64
	TargetPinned bool
	// RequireTarget reports a missing, stale or unavailable target as a failure.
	RequireTarget bool

	// TargetOwner 与 TargetTurnID 是两条独立的钉住闸门：workflow 层取消某个
	// RunflowNode 时带上它的 ID，活跃回合的 owner（registerActiveTurn 登记）对不上
	// 就丢弃。共享会话上「此刻活跃的那一轮」可能属于兄弟节点，按会话取消会
	// 误伤它的在飞回合（I-1）。
	TargetOwner string
}

type SuggestSessionNameInput struct {
	RootID       string
	SessionKey   string
	Agent        string
	Model        string
	FirstMessage string
}

// pendingQuestionSession 由 agent 适配层实现：ask_user 仍在等用户作答时，
// questionWaits 非空。刷新 / 切换会话时前端补发的 cancel 不能再把卡片收口。
type pendingQuestionSession interface {
	HasPendingQuestion() bool
}

func (s *Service) CancelSessionTurn(ctx context.Context, in CancelSessionTurnInput) error {
	if err := s.ensureRegistry(); err != nil {
		return err
	}
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return err
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		return errors.New("session key required")
	}
	// 用户显式停止（前端带 pinned target turn）不能掐掉溢出后的有界压缩：
	// 现场是用户看到「完成后请重新发送」后按停止再发，压缩被 abort，G-QT 待办
	// 随即按「用户新回合」丢弃，自动重发永远没机会执行。内部 cancel（无 pinned
	// 目标）照常放行，task/workflow 的收尾不受影响。
	if in.TargetPinned && in.TargetTurnID > 0 {
		if tracker := s.hygieneTracker(); tracker != nil && tracker.CompactPending(in.RootID, key) {
			log.Printf("[session] turn.cancel.rejected root=%s session=%s target_turn=%d reason=compact_pending", in.RootID, key, in.TargetTurnID)
			return errors.New("压缩中，完成后会自动继续，请勿取消")
		}
	}
	if strings.HasPrefix(key, "transient-") {
		active := getActiveTurn(in.RootID, key)
		if active == nil || staleCancelTarget(in, active) {
			if in.RequireTarget {
				return errors.New("target turn is no longer active")
			}
			return nil
		}
		if active.session != nil {
			if questionSession, ok := active.session.(pendingQuestionSession); ok && questionSession.HasPendingQuestion() {
				log.Printf("[session] turn.cancel.rejected root=%s session=%s reason=ask_waiting", in.RootID, key)
				if in.RequireTarget {
					return errors.New("turn is waiting for an answer")
				}
				return nil
			}
		}
		if !in.RequireTarget {
			active.cancel()
		}
		if active.session != nil {
			if err := active.session.CancelCurrentTurn(); err != nil {
				log.Printf("[session] turn.cancel.error root=%s session=%s err=%v", in.RootID, key, err)
				if in.RequireTarget {
					return err
				}
			}
		}
		if in.RequireTarget {
			active.cancel()
		}
		return nil
	}
	current, err := manager.Get(ctx, key, 0)
	if err != nil {
		return err
	}
	active := getActiveTurn(in.RootID, current.Key)
	if active == nil || staleCancelTarget(in, active) {
		if in.RequireTarget {
			return errors.New("target turn is no longer active")
		}
		return nil
	}
	if active.session != nil {
		if questionSession, ok := active.session.(pendingQuestionSession); ok && questionSession.HasPendingQuestion() {
			log.Printf("[session] turn.cancel.rejected root=%s session=%s reason=ask_waiting", in.RootID, current.Key)
			if in.RequireTarget {
				return errors.New("turn is waiting for an answer")
			}
			return nil
		}
		// Let the runtime emit its own turn boundary after interrupt. Canceling
		// turnCtx first can dequeue the current waiter, so a late ResultMessage
		// may be delivered to the next queued turn.
		if err := active.session.CancelCurrentTurn(); err != nil {
			log.Printf("[session] turn.cancel.error root=%s session=%s err=%v", in.RootID, current.Key, err)
			active.cancel()
			return err
		}
		return nil
	}
	active.cancel()
	return nil
}

// backgroundTurnInterrupter 是可选 agent 能力：中断「没有登记回合」的 CLI 自发代次。
// 目前只有 claude 实现；codex/acp 不参与，调用方按未实现处理。
type backgroundTurnInterrupter interface {
	InterruptBackgroundTurn() error
}

// InterruptSessionWithoutTurn 把用户的停止意图送给没有登记回合、但仍在出流的会话。
//
// 背景：CLI 自发代次（task-notification / 后台子代理回执 / 自动压缩后续跑）不经过
// SendMessage，activeTurns 里没有条目，CancelSessionTurn 的旧行为是静默 no-op ——
// 用户点了停止，interrupt 从未送进 CLI（2026-12-12 本机会话现场）。
//
// 返回是否真的把 interrupt 送给了活会话；找不到活会话或 agent 不支持时返回
// (false, nil)，让调用方自己决定要不要收灯。
func (s *Service) InterruptSessionWithoutTurn(ctx context.Context, rootID, sessionKey string) (bool, error) {
	if err := s.ensureRegistry(); err != nil {
		return false, err
	}
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return false, errors.New("session key required")
	}
	manager, err := s.Registry.GetSessionManager(rootID)
	if err != nil {
		return false, err
	}
	current, err := manager.Get(ctx, key, 0)
	if err != nil || current == nil {
		return false, err
	}
	agentName := strings.TrimSpace(session.InferAgentFromSession(current))
	if agentName == "" {
		return false, nil
	}
	pool := s.Registry.GetAgentPool()
	if pool == nil {
		return false, nil
	}
	live, ok := pool.Get(agentPoolSessionKey(current.Key, agentName))
	if !ok || live == nil {
		return false, nil
	}
	interrupter, ok := live.(backgroundTurnInterrupter)
	if !ok {
		return false, nil
	}
	// 最后一刻复查：期间若已有新回合登记，interrupt 会打到用户/别的客户端刚起的
	// 那一轮上（stale cancel 语义）。这里放弃，让正常取消路径去处理。
	if ActiveTurnID(rootID, current.Key) != 0 {
		return false, nil
	}
	if err := interrupter.InterruptBackgroundTurn(); err != nil {
		log.Printf("[session] turn.cancel.orphan_interrupt.error root=%s session=%s agent=%s err=%v", rootID, current.Key, agentName, err)
		return false, err
	}
	log.Printf("[session] turn.cancel.orphan_interrupt root=%s session=%s agent=%s outcome=sent", rootID, current.Key, agentName)
	return true, nil
}
