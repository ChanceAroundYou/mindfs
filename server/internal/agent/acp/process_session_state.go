package acp

import (
	"context"
	"strings"
	"sync"
	"time"

	types "mindfs/server/internal/agent/types"

	acp "github.com/coder/acp-go-sdk"
)

type CapabilitySnapshot struct {
	PromptSupportsAudio   bool
	PromptSupportsImage   bool
	PromptSupportsContext bool
	SupportsSessionClose  bool
	SupportsSessionResume bool
}

type stderrHintState struct {
	mu            sync.Mutex
	expectMessage bool
	message       string
	messageAt     time.Time
}

type sessionState struct {
	agy                    agyState
	ID                     acp.SessionId
	models                 *acp.SessionModelState
	modes                  *acp.SessionModeState
	configOptions          []acp.SessionConfigOption
	commands               []acp.AvailableCommand
	commandsSeen           bool
	commandsReady          chan struct{}
	contextWindow          types.ContextWindow
	contextUsageUpdateSeen bool
	lastUsage              cumulativeTokenUsage
	onUpdate               func(SessionUpdate)
	agyHandler             func(SessionUpdate)
	workerLease            *types.WorkerLease
	mu                     sync.RWMutex
}

type cumulativeTokenUsage struct {
	inputTokens      int
	outputTokens     int
	cacheReadTokens  int
	cacheWriteTokens int
}

type qwenSlashCommandNotification struct {
	SessionID   string `json:"sessionId"`
	Command     string `json:"command"`
	MessageType string `json:"messageType"`
	Message     string `json:"message"`
}

func (s *sessionState) setOnUpdate(onUpdate func(SessionUpdate)) {
	s.mu.Lock()
	s.onUpdate = onUpdate
	s.mu.Unlock()
}

func (s *sessionState) getOnUpdate() func(SessionUpdate) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.agyHandler != nil {
		return s.agyHandler
	}
	return s.onUpdate
}

func (s *sessionState) setWorkerLease(lease *types.WorkerLease) {
	s.mu.Lock()
	s.workerLease = lease
	s.mu.Unlock()
}

func (s *sessionState) getWorkerLease() *types.WorkerLease {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.workerLease
}

func (s *sessionState) setModels(models *acp.SessionModelState) {
	s.mu.Lock()
	s.models = models
	s.mu.Unlock()
}

func (s *sessionState) getModels() *acp.SessionModelState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.models
}

func (s *sessionState) setModes(modes *acp.SessionModeState) {
	s.mu.Lock()
	s.modes = modes
	s.mu.Unlock()
}

func (s *sessionState) getModes() *acp.SessionModeState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.modes
}

func (s *sessionState) setConfigOptions(options []acp.SessionConfigOption) {
	s.mu.Lock()
	s.configOptions = cloneConfigOptions(options)
	s.mu.Unlock()
}

func (s *sessionState) getConfigOptions() []acp.SessionConfigOption {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneConfigOptions(s.configOptions)
}

func (s *sessionState) setCommands(commands []acp.AvailableCommand) {
	s.mu.Lock()
	if len(commands) == 0 {
		s.commands = nil
	} else {
		s.commands = append([]acp.AvailableCommand(nil), commands...)
	}
	if !s.commandsSeen {
		// 第一次命令通知（哪怕广告的是空表）就结束等待：探测不必再等满窗口。
		s.commandsSeen = true
		if s.commandsReady == nil {
			s.commandsReady = make(chan struct{})
		}
		close(s.commandsReady)
	}
	s.mu.Unlock()
}

// waitCommands 等到 agent 发来第一份命令表，或 ctx/兜底时限先到。
// ACP 的 available_commands_update 在 session/new 之后异步到达，探测若立刻读缓存
// 会必然读到空表；这里只在「还没收到过任何命令通知」时等待。
func (s *sessionState) waitCommands(ctx context.Context, maxWait time.Duration) {
	s.mu.Lock()
	if s.commandsSeen || len(s.commands) > 0 {
		s.mu.Unlock()
		return
	}
	if s.commandsReady == nil {
		s.commandsReady = make(chan struct{})
	}
	ready := s.commandsReady
	s.mu.Unlock()

	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-ready:
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (s *sessionState) advertisesCommand(name string) bool {
	name = strings.TrimSpace(name)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, command := range s.commands {
		if strings.EqualFold(strings.TrimSpace(command.Name), name) {
			return true
		}
	}
	return false
}

func (s *sessionState) getCommands() []acp.AvailableCommand {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.commands) == 0 {
		return nil
	}
	return append([]acp.AvailableCommand(nil), s.commands...)
}

func (s *sessionState) setContextWindow(contextWindow types.ContextWindow) {
	s.mu.Lock()
	s.contextWindow = contextWindow
	s.mu.Unlock()
}

func (s *sessionState) getContextWindow() types.ContextWindow {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.contextWindow
}

func (s *sessionState) setUsageUpdate(used, size int) {
	s.mu.Lock()
	if size > 0 {
		s.contextWindow.ModelContextWindow = size
	}
	s.contextWindow.TotalTokens = max(0, used)
	s.contextUsageUpdateSeen = true
	s.mu.Unlock()
}

func (s *sessionState) hasContextUsageUpdate() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.contextUsageUpdateSeen
}

func (s *sessionState) tokenUsageForPrompt(agentName string, usage *acp.Usage) *types.TokenUsage {
	if usage == nil {
		return nil
	}
	current := cumulativeTokenUsage{
		inputTokens:  max(0, usage.InputTokens),
		outputTokens: max(0, usage.OutputTokens),
	}
	if usage.CachedReadTokens != nil {
		current.cacheReadTokens = max(0, *usage.CachedReadTokens)
	}
	if usage.CachedWriteTokens != nil {
		current.cacheWriteTokens = max(0, *usage.CachedWriteTokens)
	}

	// DSH's ACP adapter resets usage for every prompt. Other agents retain
	// the existing cumulative-counter behavior until their semantics are verified.
	var previous cumulativeTokenUsage
	if agentName != "dsh" {
		s.mu.Lock()
		previous = s.lastUsage
		s.lastUsage = current
		s.mu.Unlock()
	}

	inputTokens := cumulativeCounterDelta(current.inputTokens, previous.inputTokens)
	outputTokens := cumulativeCounterDelta(current.outputTokens, previous.outputTokens)
	result := &types.TokenUsage{
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
	}
	if usage.CachedReadTokens != nil {
		value := cumulativeCounterDelta(current.cacheReadTokens, previous.cacheReadTokens)
		result.CacheReadTokens = &value
		result.InputTokens = max(result.InputTokens, value)
	}
	if usage.CachedWriteTokens != nil {
		value := cumulativeCounterDelta(current.cacheWriteTokens, previous.cacheWriteTokens)
		result.CacheWriteTokens = &value
		result.InputTokens = max(result.InputTokens, value)
	}
	if result.InputTokens == 0 && result.OutputTokens == 0 && result.CacheReadTokens == nil && result.CacheWriteTokens == nil {
		return nil
	}
	return result
}

func cumulativeCounterDelta(current, previous int) int {
	if current < previous {
		return current
	}
	return current - previous
}
