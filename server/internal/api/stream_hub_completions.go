package api

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/notify"
)

// SessionCompletion 是一条「这一轮已经跑完」的账本行。
//
// 它存在的唯一理由是**补发**：客户端的完成判定是「上一帧在 replying、这一帧不在了」
// 的边沿检测，一旦手机在后台被系统杀掉 / 进了长时间 Doze，那一轮跑完的时刻它根本没
// 在线，边沿永远不会发生 —— 用户看到的就是「后台时间一长，完成提醒全丢」。
// 有了这份按单调 seq 编号的短账本，客户端只要报出自己消费到哪一条，醒来后第一帧就能
// 把期间漏掉的完成一次性补齐（服务端保证至少一次，客户端按 seq 去重）。
type SessionCompletion struct {
	Seq          uint64    `json:"seq"`
	RootID       string    `json:"rootId"`
	SessionKey   string    `json:"sessionKey"`
	SessionTitle string    `json:"sessionTitle"`
	Summary      string    `json:"summary"`
	CompletedAt  time.Time `json:"completedAt"`
	// SubSession 为真时客户端只推进游标、不弹提醒（子任务完成不该打扰）。
	SubSession bool `json:"subSession,omitempty"`
	// Silent 为真时同样只推进游标、不弹提醒：这一轮是任务内部的一步（工作流节点回合
	// / 看板里的内部续轮），对用户不是「我的对话有答复了」。
	Silent bool `json:"silent,omitempty"`
	// TaskSession 标记这条属于任务会话的普通回合：完成标题用「会话完成」，
	// 任务终态行（Kind="task:<status>"）才是「任务完成 / 失败 / 取消」。
	TaskSession bool `json:"taskSession,omitempty"`
	// Kind 为空表示会话回合；"task:<status>" 表示看板任务终态，客户端据此选状态文案。
	Kind string `json:"kind,omitempty"`
	// Read 为真表示某台设备已查看过这条完成。补发时客户端只推进游标、不再弹提醒；
	// 已弹过的设备靠 ReadsSince 的已读事件把通知撤掉。
	Read bool `json:"read,omitempty"`
}

// CompletionRead 是一次「已读回执」事件。它单独编号（而不是复用完成 seq）：
// 读发生在完成之后，客户端可能已经越过那条完成，只有独立游标才能把撤销送到。
type CompletionRead struct {
	Seq           uint64    `json:"seq"`
	CompletionSeq uint64    `json:"completionSeq"`
	RootID        string    `json:"rootId"`
	SessionKey    string    `json:"sessionKey"`
	ReadAt        time.Time `json:"readAt"`
}

const (
	completionRingLimit = 256
	// 完成提示与已读回执都只保留 6 小时：超过这个时间的提醒已无查看意义，
	// 客户端侧也会按同一时长自动消失。
	completionRingTTL = 6 * time.Hour
	// 被归档/删除的会话在此时长内不再产生完成提示；运行中的回合通常很快收尾，
	// 6 小时足够覆盖「归档后这一轮才跑完」的竞态。
	completionSuppressTTL = 6 * time.Hour
)

// completionRing 是一个只追加的定长环，按进程生命周期编号。
//
// epoch 用来识别「服务端重启过」：重启后 seq 从 0 重新开始，而客户端游标可能还停在
// 旧进程的某个大数上。客户端发现 epoch 变了（或 seq 比自己的游标还小）就只重设游标、
// 不补发 —— 旧进程账本已经没了，补不出来。
type completionRing struct {
	mu         sync.Mutex
	epoch      string
	seq        uint64
	items      []SessionCompletion
	readSeq    uint64
	reads      []CompletionRead
	suppressed map[string]time.Time
}

func newCompletionRing() *completionRing {
	return &completionRing{
		epoch:      strconv.FormatInt(time.Now().UTC().UnixNano(), 36),
		suppressed: map[string]time.Time{},
	}
}

func completionSuppressKey(rootID, sessionKey string) string {
	return strings.TrimSpace(rootID) + "\x1f" + strings.TrimSpace(sessionKey)
}

// Append 记一条完成，返回它的 seq。超出容量或超过 TTL 的旧行按先进先出丢弃。
func (r *completionRing) Append(item SessionCompletion, now time.Time) uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneSuppressedLocked(now)
	if until, ok := r.suppressed[completionSuppressKey(item.RootID, item.SessionKey)]; ok && until.After(now.UTC()) {
		return 0
	}
	r.seq++
	item.Seq = r.seq
	if item.CompletedAt.IsZero() {
		item.CompletedAt = now.UTC()
	}
	r.items = append(r.items, item)
	r.pruneLocked(now)
	return item.Seq
}

// Since 返回 seq 大于 cursor 的行（可能为空），以及当前最大 seq 与 epoch。
func (r *completionRing) Since(cursor uint64) ([]SessionCompletion, uint64, string) {
	if r == nil {
		return nil, 0, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(time.Now())
	var out []SessionCompletion
	for _, item := range r.items {
		if item.Seq > cursor {
			out = append(out, item)
		}
	}
	return out, r.seq, r.epoch
}

// Head 返回当前最大 seq 与 epoch（不返回行）：首次播种只要这两个数。
func (r *completionRing) Head() (uint64, string) {
	if r == nil {
		return 0, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seq, r.epoch
}

// MarkRead 把某个会话下仍未读的完成标成已读，并各记一条已读回执事件。
// 返回本次新标已读的条数。归档/删除也走这里：清掉提示与「用户看过」是同一语义。
func (r *completionRing) MarkRead(rootID, sessionKey string, now time.Time) int {
	if r == nil {
		return 0
	}
	rootID = strings.TrimSpace(rootID)
	sessionKey = strings.TrimSpace(sessionKey)
	if rootID == "" && sessionKey == "" {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now = now.UTC()
	r.pruneLocked(now)
	marked := 0
	for i := range r.items {
		item := &r.items[i]
		if item.Read || item.RootID != rootID || item.SessionKey != sessionKey {
			continue
		}
		item.Read = true
		r.readSeq++
		r.reads = append(r.reads, CompletionRead{
			Seq:           r.readSeq,
			CompletionSeq: item.Seq,
			RootID:        item.RootID,
			SessionKey:    item.SessionKey,
			ReadAt:        now,
		})
		marked++
	}
	r.pruneReadsLocked(now)
	return marked
}

// ReadsSince 返回 readSeq 大于 cursor 的已读回执，以及当前最大 readSeq 与 epoch。
func (r *completionRing) ReadsSince(cursor uint64) ([]CompletionRead, uint64, string) {
	if r == nil {
		return nil, 0, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneReadsLocked(time.Now())
	var out []CompletionRead
	for _, item := range r.reads {
		if item.Seq > cursor {
			out = append(out, item)
		}
	}
	return out, r.readSeq, r.epoch
}

// ReadHead 返回当前最大 readSeq 与 epoch（播种用，不带历史）。
func (r *completionRing) ReadHead() (uint64, string) {
	if r == nil {
		return 0, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readSeq, r.epoch
}

// HasReadSince 供长轮询等待循环判断已读回执是否也该提前返回。
func (r *completionRing) HasReadSince(cursor uint64) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reads) > 0 && r.reads[len(r.reads)-1].Seq > cursor
}

func (r *completionRing) Suppress(rootID, sessionKey string, now time.Time) {
	if r == nil {
		return
	}
	key := completionSuppressKey(rootID, sessionKey)
	if key == "\x1f" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.suppressed[key] = now.UTC().Add(completionSuppressTTL)
}

func (r *completionRing) Unsuppress(rootID, sessionKey string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.suppressed, completionSuppressKey(rootID, sessionKey))
}

// HasSince 只回答「有没有比 cursor 更新的行」—— 等待循环每 200ms 调一次，必须常数级。
func (r *completionRing) HasSince(cursor uint64) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.items) > 0 && r.items[len(r.items)-1].Seq > cursor
}

func (r *completionRing) pruneLocked(now time.Time) {
	cutoff := 0
	if len(r.items) > completionRingLimit {
		cutoff = len(r.items) - completionRingLimit
	}
	expireBefore := now.UTC().Add(-completionRingTTL)
	for cutoff < len(r.items) && r.items[cutoff].CompletedAt.Before(expireBefore) {
		cutoff++
	}
	if cutoff > 0 {
		r.items = append([]SessionCompletion(nil), r.items[cutoff:]...)
	}
}

func (r *completionRing) pruneReadsLocked(now time.Time) {
	cutoff := 0
	if len(r.reads) > completionRingLimit {
		cutoff = len(r.reads) - completionRingLimit
	}
	expireBefore := now.UTC().Add(-completionRingTTL)
	for cutoff < len(r.reads) && r.reads[cutoff].ReadAt.Before(expireBefore) {
		cutoff++
	}
	if cutoff > 0 {
		r.reads = append([]CompletionRead(nil), r.reads[cutoff:]...)
	}
}

func (r *completionRing) pruneSuppressedLocked(now time.Time) {
	now = now.UTC()
	for key, until := range r.suppressed {
		if !until.After(now) {
			delete(r.suppressed, key)
		}
	}
}

// RecordCompletion 把一轮结束记进补发账本。调用点在 EndSessionTurn —— 与通知、广播
// 同一处，保证「会话从 pending 表消失」和「完成入账」是同一个时刻。
func (h *StreamHub) RecordCompletion(snapshot PendingSessionSnapshot, sessionKey string) uint64 {
	if h == nil || h.completions == nil {
		return 0
	}
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return 0
	}
	// RootID 为空的条目是「没有置过 pending 的回合」（例如内部续轮直接在别处收尾）。
	// 它不曾在 ListReplyingSessions 里出现过，也就从来不会有边沿检测提醒 —— 记进账本
	// 只会让客户端醒来时弹一条没有项目名、没有标题的空提醒。
	if strings.TrimSpace(snapshot.RootID) == "" {
		return 0
	}
	return h.completions.Append(SessionCompletion{
		RootID:       snapshot.RootID,
		SessionKey:   key,
		SessionTitle: snapshot.SessionTitle,
		// 补发的正文与实时推送同规则：去 Markdown、留尾部 —— 否则同一条会话在
		// 「当时在线」和「稍后补发」两条路上读起来完全不一样。
		Summary:     notify.PlainText(snapshot.Summary, notify.BodyMaxRunes),
		CompletedAt: time.Now().UTC(),
		SubSession:  snapshot.SubSession,
		Silent:      snapshot.SilentCompletion,
		TaskSession: snapshot.TaskSession,
	}, time.Now())
}

// BroadcastTaskCompletion 记一条看板任务终态。它和会话回合共用同一份补发账本，
// 这样 Android 离线醒来后仍能收到「任务完成」，不会与会话完成混淆。
func (h *StreamHub) BroadcastTaskCompletion(rootID, taskID, taskTitle, status, summary string) {
	if h == nil || h.completions == nil || blank(taskID) {
		return
	}
	h.completions.Append(SessionCompletion{
		RootID:       strings.TrimSpace(rootID),
		SessionKey:   "task:" + strings.TrimSpace(taskID),
		SessionTitle: strings.TrimSpace(taskTitle),
		Summary:      notify.PlainText(summary, notify.BodyMaxRunes),
		Kind:         "task:" + strings.TrimSpace(status),
	}, time.Now())
}

// CompletionsSince 是补发端点的读数口。
func (h *StreamHub) CompletionsSince(cursor uint64) ([]SessionCompletion, uint64, string) {
	if h == nil || h.completions == nil {
		return nil, 0, ""
	}
	return h.completions.Since(cursor)
}

// HasCompletionsSince 供长轮询等待循环判断是否该提前返回。
func (h *StreamHub) HasCompletionsSince(cursor uint64) bool {
	if h == nil || h.completions == nil {
		return false
	}
	return h.completions.HasSince(cursor)
}

// CompletionHead 返回账本当前的最大 seq 与 epoch（播种用，不带历史行）。
func (h *StreamHub) CompletionHead() (uint64, string) {
	if h == nil || h.completions == nil {
		return 0, ""
	}
	return h.completions.Head()
}

// MarkCompletionRead 标记会话的完成为已读，并把已读回执推进给其他设备。
func (h *StreamHub) MarkCompletionRead(rootID, sessionKey string) int {
	if h == nil || h.completions == nil {
		return 0
	}
	return h.completions.MarkRead(rootID, sessionKey, time.Now())
}

// CompletionReadsSince 是已读回执的补发读数口。
func (h *StreamHub) CompletionReadsSince(cursor uint64) ([]CompletionRead, uint64, string) {
	if h == nil || h.completions == nil {
		return nil, 0, ""
	}
	return h.completions.ReadsSince(cursor)
}

// HasCompletionReadsSince 供长轮询等待循环判断已读回执是否也该提前返回。
func (h *StreamHub) HasCompletionReadsSince(cursor uint64) bool {
	if h == nil || h.completions == nil {
		return false
	}
	return h.completions.HasReadSince(cursor)
}

// CompletionReadHead 返回账本当前的最大 readSeq 与 epoch（播种用）。
func (h *StreamHub) CompletionReadHead() (uint64, string) {
	if h == nil || h.completions == nil {
		return 0, ""
	}
	return h.completions.ReadHead()
}

// SuppressCompletion 让某个会话在 suppress TTL 内不再产生完成提示。
func (h *StreamHub) SuppressCompletion(rootID, sessionKey string) {
	if h == nil || h.completions == nil {
		return
	}
	h.completions.Suppress(rootID, sessionKey, time.Now())
}

// UnsuppressCompletion 在取消归档时恢复该会话的完成提示。
func (h *StreamHub) UnsuppressCompletion(rootID, sessionKey string) {
	if h == nil || h.completions == nil {
		return
	}
	h.completions.Unsuppress(rootID, sessionKey)
}
