package claude

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/logs"
	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

const chunkFlushThreshold = 24

type deltaType string

const (
	deltaTypeText     deltaType = "text"
	deltaTypeThinking deltaType = "thinking"
)

type subagentMeta struct {
	ItemID          string
	ParentToolUseID string
	TaskID          string
	SubagentType    string
	TaskDescription string
	// MessageID 是本条 AssistantMessage 在 claude 转录里的 `uuid`。
	// 它随 chunk 一起上行，最终落进助手的 agent_id（桥梁键）。
	MessageID string
}

type claudeTaskInfo struct {
	ToolUseID       string
	TaskType        string
	Description     string
	SubagentType    string
	TaskDescription string
}

type session struct {
	projectGate *projectGate
	client      *claudeagent.Client
	stream      *claudeagent.Stream
	// cancelStream 结束初始化时派生出的上下文；Stream 的生命周期与它绑定，
	// 必须在 Close 时调用（否则 ctx 泄漏）。
	cancelStream context.CancelFunc

	mu               sync.RWMutex
	emitMu           sync.Mutex // 权限回调和消息流从不同协程写同一条时间线。
	onUpdate         func(types.Event)
	sessionID        string
	sessionKey       string
	model            string
	planMode         bool
	context          types.ContextWindow
	windowReport     fold.WindowObservation
	windowGeneration uint64
	windowEpoch      uint64
	windowReportMu   sync.Mutex
	windowObserver   ContextWindowObserver
	// initModel / resultModel 供一次性派发的回执使用：init 是 CLI 承认的选择器，
	// result 的 modelUsage 是唯一的兜底自报值（assistant.message.model 只能从转录读）。
	initModel         string
	resultModel       string
	subagentSelectors map[string]string

	sendMu          sync.Mutex
	turnMu          sync.Mutex
	turns           []chan error
	turnInterrupted bool
	chatTurnID      string
	chatTurnCtx     context.Context
	chatTurnReady   bool
	chatTicket      *chatSteerTicket
	chatQuestions   int

	// turnGen 是本地回合/generation 关联计数器：每次 enqueueTurn 单调 +1。无法关联到
	// 当前 generation 的 result 不能永久 ignored —— 由 unknownTimer 在有限窗口后经既有
	// 取消收口状态机兜底收口（见 session_turn.go 的 armUnknownResultConvergence）。
	// 以下字段均由 turnMu 保护。
	turnGen             uint64
	unknownTimer        *time.Timer
	unknownTimerWaiter  chan error
	unknownTimerGen     uint64
	unknownLastActivity time.Time
	// unknownConvergeGrace 是测试用覆盖；0 表示用包级默认 unknownResultConvergeGrace。
	// unknownGrace 是本次武装实际使用的窗口（真实运行读它，避免与测试共享包级变量竞态）。
	unknownConvergeGrace time.Duration
	unknownGrace         time.Duration

	closeOnce sync.Once
	turn      types.TurnCanceler

	agentDebugLog *logs.AgentLogger

	rootPath string
	baseEnv  map[string]string
	// toolPolicy 非空时启用 deny-by-default 工具闸门（Task Router 会话）。
	// 普通会话为 nil，handleCanUseTool 行为完全不变。
	toolPolicy *types.ToolPolicy
	// workerLease 非空时把受管 Worker 执行边界接到权限回调；普通会话为 nil。
	workerLease *types.WorkerLease

	streamLanes     map[string]*claudeStreamLane
	streamSeq       uint64
	streamReset     atomic.Bool
	pendingTextItem string
	seenFinals      map[string]bool
	sawDelta        bool
	sawMessageText  bool
	pendingText     strings.Builder
	pendingThinking strings.Builder

	// turnText 累积**本轮**已流出的助手正文尾部，供 isTurnBoundaryResult 的内容判据
	// 比对（见 session_turn.go）。只留尾部：终结 result 的正文就是这一轮的收尾正文。
	turnText turnTextTail

	pendingToolMu    sync.Mutex
	pendingToolCalls map[string]types.ToolCall
	pendingToolGen   map[string]uint64
	taskInfos        map[string]claudeTaskInfo

	questionMu    sync.Mutex
	questionWaits map[string]chan askUserAnswerResult
	// emittedAskUsers 记录已经发过 tool_call 的 AskUserQuestion callID。
	// SDK 会对同一次提问走两条独立路径（CanUseTool 回调 → awaitAskUserQuestion，
	// 以及 AssistantMessage 的 tool_use 块 → handleAssistantMessage），两者 CallID
	// 相同但来自不同 goroutine、先后次序不定。谁先到谁发射，后者跳过，避免同一张
	// ask_user 卡被发两次（实测 2026-09-12 症状 1：卡片与推理文本各出现两份）。
	// 条目随会话结束释放，不回收 —— 为什么不能提前回收见 claimAskUserEmit 的注释。
	emittedAskUsers map[string]struct{}
}

func (s *session) ProcessID() int {
	if s == nil || s.client == nil {
		return 0
	}
	return s.client.ProcessID()
}

func (s *session) CurrentModel() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.model)
}

func (s *session) SetModel(ctx context.Context, model string) error {
	if s == nil || s.stream == nil {
		return errors.New("claude session not initialized")
	}
	trimmed := canonicalClaudeModel(model)
	if err := s.stream.SetModel(ctx, s.resolveClaudeModelArg(model)); err != nil {
		return err
	}
	s.mu.Lock()
	s.model = trimmed
	s.mu.Unlock()
	s.invalidateWindow()
	return nil
}

func (s *session) SetPlanMode(ctx context.Context, enabled bool) error {
	if s == nil || s.stream == nil {
		return errors.New("claude session not initialized")
	}
	mode := claudeagent.PermissionModeDefault
	if enabled {
		mode = claudeagent.PermissionModePlan
	}
	if err := s.stream.SetPermissionMode(ctx, mode); err != nil {
		return err
	}
	s.mu.Lock()
	s.planMode = enabled
	s.mu.Unlock()
	return nil
}

func (s *session) SetMode(_ context.Context, _ string) error {
	return nil
}

func (s *session) ListModes(_ context.Context) (types.ModeList, error) {
	return types.ModeList{}, nil
}

func (s *session) ListCommands(ctx context.Context) (types.CommandList, error) {
	_ = ctx
	if s.client == nil {
		return types.CommandList{}, errors.New("claude session not initialized")
	}
	supported := s.client.InitializationInfo().Commands
	commands := make([]types.CommandInfo, 0, len(supported))
	for _, command := range supported {
		name := strings.TrimSpace(command.Name)
		if name == "" || strings.EqualFold(name, "keybindings-help") {
			continue
		}
		commands = append(commands, types.CommandInfo{
			Name:         name,
			Description:  strings.TrimSpace(command.Description),
			ArgumentHint: strings.TrimSpace(command.ArgumentHint),
		})
	}
	log.Printf("[agent/claude] commands.cached session=%s count=%d", s.sessionKey, len(commands))
	return types.CommandList{Commands: commands}, nil
}

func (s *session) OnUpdate(onUpdate func(types.Event)) {
	s.mu.Lock()
	s.onUpdate = onUpdate
	s.mu.Unlock()
}

func (s *session) SessionID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sessionID
}

func (s *session) ContextWindow(_ context.Context) (types.ContextWindow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.context, nil
}

// cancelConvergeTimeout 是「interrupt 已 ACK 但无 result 到达」的兜底收口窗口。
// 只在用户显式取消后启用：健康 generation 被 interrupt 后通常 1–2s 内就会产出
// result（G-XD 路径收口），兜底不会触发；只有 CLI 空闲、interrupt 为 no-op 时才
// 等满该窗口再强制收口（G-XL 停滞子情形）。
var cancelConvergeTimeout = 8 * time.Second

// unknownResultConvergeGrace 是「无法关联到当前 generation 的 result」的兜底收口窗口。
//
// 后台 task-notification 收尾 result 的 origin 常常是 task-notification、内容又可能与已
// 流出正文对不上，会落入 result.ignored（G-KG/G-XR）。健康回合里它只是中途插入的通知，
// 助手仍在产出 —— delta/工具/进度会重置本窗口；只有当它其实是这一代的收尾、此后彻底静默
// 且无挂起工具/提问时，才在窗口耗尽后经既有取消收口状态机强制收口，把「永久 ignored」
// 收敛成「有限窗口后收口」。窗口取得比 cancelConvergeTimeout 宽，避免误杀长静默工具调用。
var unknownResultConvergeGrace = 2 * time.Minute

// InterruptBackgroundTurn 停掉「没有登记回合」的 CLI 自发代次（task-notification /
// 后台子代理回执 / 自动压缩后的续跑）。
//
// 与 CancelCurrentTurn 只差一处：**不武装** turnInterrupted、不武装看门狗。这些
// 代次没有 MindFS waiter 可收口，武装只会把取消标志留给下一个不相干的 result ——
// 后果是下一轮用户回合里任意一条非边界 result 被误判成「已取消」而提前收口。
// interrupt 在 CLI 空闲时本来就是 no-op（G-XL 已覆盖），不需要额外护栏。
func (s *session) InterruptBackgroundTurn() error {
	if s.stream == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.stream.Interrupt(ctx); err != nil {
		return err
	}
	log.Printf("[agent/claude] turn.cancel session=%s outcome=background_interrupt_ack", s.sessionKey)
	return nil
}

func (s *session) CancelCurrentTurn() error {
	s.invalidateChatSteer()
	s.cancelPendingQuestions(errors.New("turn canceled"))
	if s.stream == nil {
		s.turn.Cancel()
		return nil
	}
	// 取消决定做出即武装：被取消的那一代无论 origin 是什么，它的 result 到达时都要
	// 收口当前回合（见 handleResultMessage）。必须在发 interrupt 之前置位 —— interrupt
	// 的 ACK 与 result 走 SDK 两条通道，顺序不定，等 ACK 回来再武装会被 result 抢先
	// （2026-12-09 pc-wsl 实测：result.ignored origin=task-notification、回合永不收口）。
	// completeTurn 会消费该标志，不会残留到下一轮。
	s.markTurnInterrupted()
	// Interrupt 会阻塞等待 CLI 确认（SDK 内部用 Background ctx，无超时）。
	// 若 CLI 正卡在长工具调用里迟迟不 ack，这里会永久挂起，卡死整个会话。
	// 用短超时包住，3s 没确认就退化为取消 turn 上下文（结束本轮）。
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.stream.Interrupt(ctx); err == nil {
		log.Printf("[agent/claude] turn.cancel session=%s outcome=interrupt_ack", s.sessionKey)
		// interrupt ACK 在 CLI 空闲时只是 no-op：不会有 result 到达，G-XD 的“武装后由
		// result 收口”路径永远等不到信号（2026-12-10 pc-wsl 停滞回合：generation 已结束、
		// 只剩 task-notification result 被忽略，5 次取消全 ACK 但回合 4 小时不收口）。
		// 兜底：ACK 后若 waiter 仍未被 result 收口，按“已取消”强制收口。
		s.armCancelWatchdog(s.currentTurnWaiter())
		return nil
	}
	log.Printf("[agent/claude] turn.cancel session=%s outcome=interrupt_timeout_fallback", s.sessionKey)
	s.turn.Cancel()
	return nil
}

func (s *session) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		s.invalidateChatSteer()
		s.cancelPendingQuestions(errors.New("claude session closed"))
		if s.cancelStream != nil {
			s.cancelStream()
			s.cancelStream = nil
		}
		if s.stream != nil {
			closeErr = s.stream.Close()
		}
		if s.client != nil {
			if err := s.client.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
		s.failPendingTurns(errors.New("claude session closed"))
		if s.projectGate != nil {
			s.projectGate.ready.Store(false)
		}
	})
	return closeErr
}
