package usecase

import (
	"strings"
	"sync"
	"time"
)

// 会话卫生三档。名字会直接进 JSON，前端按它决定胶囊的颜色与可点的动作。
const (
	// HygieneStateNormal: 既不够久也不够大，胶囊维持原样。
	HygieneStateNormal = "normal"
	// HygieneStateNotice: 上下文已经很大但会话还不算久 —— 只提示，永不自动压缩。
	HygieneStateNotice = "notice"
	// HygieneStateHint: 又久又大，提示用户可手动压缩。
	HygieneStateHint = "hint"
	// HygieneStateDisabled: 节点关掉了这个特性。
	HygieneStateDisabled = "disabled"
)

// hygieneDefaultContextWindow 是上下文窗口未知时的判定基准。窗口由 harness 上报，
// 但旧会话、导入会话与部分中转都可能没有这个数；用一个固定基准比「不知道就不判」
// 更安全 —— 后者会让这些会话永远进不了 hint 档。
const hygieneDefaultContextWindow = 200000

// HygieneConfig 是一个节点上的会话卫生策略。零值等于关闭，由配置层显式打开。
type HygieneConfig struct {
	Enabled       bool
	ActiveSeconds int
	// ContextPercent 是「大」的阈值，按上下文窗口的百分比算。相对阈值让同一策略
	// 在 200k 与 272k 窗口上含义一致；绝对 token 数在两种窗口下差出一整个会话。
	ContextPercent int
	IdleGapSeconds int
	// Harness 按 harness 覆盖；零值字段沿用全局值。
	Harness map[string]HygieneConfig
}

// HygieneSnapshot 是判定所需的全部输入，来自会话本身的持久状态与进程内累计。
type HygieneSnapshot struct {
	ActiveSeconds int
	ContextTokens int
	// ContextWindow 是 harness 上报的窗口；<=0 时按 hygieneDefaultContextWindow 算。
	ContextWindow int
	AutoFailed    bool
}

// HygieneView 保留旧客户端的轮数字段，固定为未启用（0、-1、false）。
type HygieneView struct {
	State                 string `json:"state"`
	Enabled               bool   `json:"enabled"`
	ActiveSeconds         int    `json:"active_seconds"`
	ContextTokens         int    `json:"context_tokens"`
	ContextWindow         int    `json:"context_window"`
	ContextPercent        int    `json:"context_percent"`
	ContextLimit          int    `json:"context_limit"`
	OverLineTurns         int    `json:"over_line_turns"`
	TurnsOverLine         int    `json:"turns_over_line"`
	TurnsUntilAutoCompact int    `json:"turns_until_auto_compact"`
	AutoCompactDue        bool   `json:"auto_compact_due"`
	AutoFailed            bool   `json:"auto_failed"`
	// 提醒允许使用兜底窗口，只有会话上报的值可用于展示容量。
	ContextWindowReported bool `json:"context_window_reported"`
	// CompactPending 表示已经排了一个 /compact 回合但还没收到 harness 的压缩事件。
	// 手动按钮按它保持禁用，避免真实压缩要几分钟时界面提前恢复成「立即压缩」。
	CompactPending bool   `json:"compact_pending"`
	CompactError   string `json:"compact_error"`
}

// EvaluateHygiene 是纯函数：同样的输入永远给出同样的三档结论。
//
// 「久」看活跃时长（空闲间隔已在累计时截断），「大」看会话最后一次上报的上下文
// token。两者同时成立才进入 hint 档；只大是 notice（用户自己决定），只久什么
// 都不做 —— 长时间的低负载对话不值得为压缩付出一次摘要请求。
func EvaluateHygiene(cfg HygieneConfig, snap HygieneSnapshot) HygieneView {
	view := HygieneView{
		Enabled:               cfg.Enabled,
		ActiveSeconds:         snap.ActiveSeconds,
		ContextTokens:         snap.ContextTokens,
		ContextWindow:         hygieneContextWindowFor(snap.ContextWindow),
		ContextWindowReported: snap.ContextWindow > 0,
		ContextPercent:        cfg.ContextPercent,
		ContextLimit:          hygieneContextLimit(cfg, snap.ContextWindow),
		TurnsUntilAutoCompact: -1,
		AutoFailed:            snap.AutoFailed,
	}
	if !cfg.Enabled {
		view.State = HygieneStateDisabled
		return view
	}
	long := cfg.ActiveSeconds > 0 && snap.ActiveSeconds >= cfg.ActiveSeconds
	limit := hygieneContextLimit(cfg, snap.ContextWindow)
	big := limit > 0 && snap.ContextTokens >= limit
	switch {
	case long && big:
		view.State = HygieneStateHint
	case big:
		view.State = HygieneStateNotice
	default:
		view.State = HygieneStateNormal
	}
	return view
}

// hygieneContextLimit 把百分比阈值换算成 token 数。百分比未配置时返回 0，
// 调用方据此判定「大」永远不成立 —— 零值配置等于关闭，不做隐式默认。
func hygieneContextLimit(cfg HygieneConfig, window int) int {
	if cfg.ContextPercent <= 0 {
		return 0
	}
	return hygieneContextWindowFor(window) * cfg.ContextPercent / 100
}

// hygieneContextWindowFor 把缺失的窗口换成判定基准；上报过的窗口原样返回。
func hygieneContextWindowFor(window int) int {
	if window <= 0 {
		return hygieneDefaultContextWindow
	}
	return window
}

type hygieneRecord struct {
	lastSeen       time.Time
	activeSeconds  float64
	autoFailed     bool
	compactPending bool
	compactError   string
	// contextStale 表示压缩事件已到、但新的 token_count 还没到。此时持久化的
	// context_tokens 仍是压缩前的旧值，不能用来解除溢出恢复的失败标记。
	contextStale bool
	// overflowResume 是「溢出压缩成功后重发这条消息」的待办。只在内存里：
	// 压缩期间进程重启就丢掉，用户看到原错误、手动重发即可（与没有本特性时一致）。
	overflowResume *OverflowResumeSpec
}

// HygieneTracker 保存会话卫生状态：进程内是热缓存，活跃时长与最近观测时刻
// 另有一份按会话落盘的快照。上下文大小每次从调用方传入（它来自已持久化的
// last_context_window），所以重启后下一次观测就能按真实时长/上下文重新判定。
type HygieneTracker struct {
	mu      sync.Mutex
	cfg     HygieneConfig
	records map[string]*hygieneRecord
	store   *hygieneStore
}

func NewHygieneTracker(cfg HygieneConfig) *HygieneTracker {
	if cfg.IdleGapSeconds <= 0 {
		cfg.IdleGapSeconds = 30 * 60
	}
	return &HygieneTracker{cfg: cfg, records: map[string]*hygieneRecord{}}
}

// ConfigFor 返回某个 harness 的有效配置；覆盖只替换非零字段。
func (t *HygieneTracker) ConfigFor(harness string) HygieneConfig {
	if t == nil {
		return HygieneConfig{}
	}
	cfg := t.cfg
	cfg.Harness = nil
	override, ok := t.cfg.Harness[strings.ToLower(strings.TrimSpace(harness))]
	if !ok {
		return cfg
	}
	if override.ActiveSeconds > 0 {
		cfg.ActiveSeconds = override.ActiveSeconds
	}
	if override.ContextPercent > 0 {
		cfg.ContextPercent = override.ContextPercent
	}
	if override.IdleGapSeconds > 0 {
		cfg.IdleGapSeconds = override.IdleGapSeconds
	}
	return cfg
}

func hygieneScope(rootID, sessionKey string) string {
	return rootID + "\x00" + sessionKey
}

// ObserveAt 记录一次「这个会话此刻有活动」，并按截断后的间隔累计活跃时长。
// 空闲超过 IdleGap 的那一段整段丢弃：挂着过夜不是「持续久」。
func (t *HygieneTracker) ObserveAt(rootID, sessionKey, harness string, at time.Time) {
	if t == nil {
		return
	}
	key := hygieneScope(rootID, sessionKey)
	cfg := t.ConfigFor(harness)
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.recordLocked(key)
	if !rec.lastSeen.IsZero() {
		gap := at.Sub(rec.lastSeen)
		if gap > 0 && gap <= time.Duration(cfg.IdleGapSeconds)*time.Second {
			rec.activeSeconds += gap.Seconds()
		}
	}
	rec.lastSeen = at
	t.persistLocked(key, rec)
}

// Snapshot 只读提示状态，不创建记录。
func (t *HygieneTracker) Snapshot(rootID, sessionKey, harness string, contextTokens, contextWindow int) HygieneView {
	snap := HygieneSnapshot{ContextTokens: contextTokens, ContextWindow: contextWindow}
	if t == nil {
		return EvaluateHygiene(HygieneConfig{}, snap)
	}
	cfg := t.ConfigFor(harness)
	t.mu.Lock()
	defer t.mu.Unlock()
	if rec := t.records[hygieneScope(rootID, sessionKey)]; rec != nil {
		snap.ActiveSeconds = int(rec.activeSeconds)
		snap.AutoFailed = rec.autoFailed
	}
	view := EvaluateHygiene(cfg, snap)
	if rec := t.records[hygieneScope(rootID, sessionKey)]; rec != nil {
		view.CompactPending = rec.compactPending
		view.CompactError = rec.compactError
	}
	return view
}

// MarkCompacted 在 harness 报告压缩后重置活跃时长和错误状态。
func (t *HygieneTracker) MarkCompacted(rootID, sessionKey string) {
	t.markCompactedAt(rootID, sessionKey, time.Now())
}

func (t *HygieneTracker) markCompactedAt(rootID, sessionKey string, at time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := hygieneScope(rootID, sessionKey)
	rec := t.recordLocked(key)
	rec.autoFailed = false
	// 成功后必须抹掉上次失败说明；否则胶囊在自动重发前仍显示「压缩没生效」，
	// 用户会再手动重发一次，又把当前回合打断。
	rec.compactError = ""
	rec.activeSeconds = 0
	rec.lastSeen = at
	t.persistLocked(key, rec)
}

// MarkContextStale 在压缩事件已到但新 token_count 未到时调用。
// 旧值还挂在 session.LastContextWindow 上，不能用它判断溢出是否恢复。
func (t *HygieneTracker) MarkContextStale(rootID, sessionKey string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recordLocked(hygieneScope(rootID, sessionKey)).contextStale = true
}

// ClearContextStale 在新 token_count 写入后调用，允许用新值判断溢出恢复状态。
func (t *HygieneTracker) ClearContextStale(rootID, sessionKey string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recordLocked(hygieneScope(rootID, sessionKey)).contextStale = false
}

// clearRecoveredFailure 只在真实上下文已退出提示带后允许下一次溢出恢复。
func (t *HygieneTracker) clearRecoveredFailure(rootID, key, harness string, tokens, window int) {
	if t == nil || tokens <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.records[hygieneScope(rootID, key)]
	if rec == nil || !rec.autoFailed || rec.contextStale {
		return
	}
	snap := HygieneSnapshot{ActiveSeconds: int(rec.activeSeconds), ContextTokens: tokens, ContextWindow: window}
	if EvaluateHygiene(t.ConfigFor(harness), snap).State != HygieneStateHint {
		rec.autoFailed = false
	}
}

// MarkAutoFailed 记录一次自动压缩失败；保留失败标记，避免溢出恢复反复触发。
func (t *HygieneTracker) MarkAutoFailed(rootID, sessionKey string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recordLocked(hygieneScope(rootID, sessionKey)).autoFailed = true
}

// MarkCompactPending 记录一次压缩回合已经排上：读口据此让「立即压缩」按钮
// 一直禁用到收到 harness 的压缩事件，而不是按前端猜的 8 秒就恢复。
func (t *HygieneTracker) MarkCompactPending(rootID, sessionKey string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.recordLocked(hygieneScope(rootID, sessionKey))
	rec.compactPending = true
	rec.compactError = ""
}

// FinishCompact 结束这一轮压缩；errText 非空时留一份可读的原因给胶囊。
func (t *HygieneTracker) FinishCompact(rootID, sessionKey, errText string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.recordLocked(hygieneScope(rootID, sessionKey))
	rec.compactPending = false
	rec.compactError = compactErrorText(errText)
}

// MarkOverflowResume 登记一次「压缩成功后重发」。后到覆盖先到：同一会话同一时刻
// 只可能有一条被溢出打断的回合（发送锁串行），覆盖即最新的那条。
func (t *HygieneTracker) MarkOverflowResume(rootID, sessionKey string, spec OverflowResumeSpec) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	copied := spec
	t.recordLocked(hygieneScope(rootID, sessionKey)).overflowResume = &copied
}

// TakeOverflowResume 取出并清除待办；调用方负责真正执行重发。
func (t *HygieneTracker) TakeOverflowResume(rootID, sessionKey string) (OverflowResumeSpec, bool) {
	if t == nil {
		return OverflowResumeSpec{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.recordLocked(hygieneScope(rootID, sessionKey))
	if rec.overflowResume == nil {
		return OverflowResumeSpec{}, false
	}
	spec := *rec.overflowResume
	rec.overflowResume = nil
	return spec, true
}

// DropOverflowResume 清掉待办并报告「原来确实有一条」，供调用方决定是否记日志。
func (t *HygieneTracker) DropOverflowResume(rootID, sessionKey string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.recordLocked(hygieneScope(rootID, sessionKey))
	if rec.overflowResume == nil {
		return false
	}
	rec.overflowResume = nil
	return true
}

// CompactPending 只读查询压缩回合是否在途；WS 的 pinned cancel 用它挡住
// 「用户重试顺手取消压缩」这条把自动重发待办打断的路径。
func (t *HygieneTracker) CompactPending(rootID, sessionKey string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.recordLocked(hygieneScope(rootID, sessionKey)).compactPending
}

// HasOverflowResume 只读查询，测试与日志用。
func (t *HygieneTracker) HasOverflowResume(rootID, sessionKey string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.recordLocked(hygieneScope(rootID, sessionKey)).overflowResume != nil
}

func compactErrorText(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	const maxRunes = 240
	if runes := []rune(text); len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return text
}

func (t *HygieneTracker) recordLocked(key string) *hygieneRecord {
	rec := t.records[key]
	if rec == nil {
		rec = &hygieneRecord{}
		t.records[key] = rec
	}
	return rec
}
