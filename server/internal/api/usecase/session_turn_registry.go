package usecase

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

const (
	switchContextTailLines = 20
	// 块流一行一块，一轮的主体回复能散成十几个块；给一个约等于 20 条交换行
	// 的块行上限，避免首次导入（agent 一条都没看过）时要求它读整份文件。
	switchContextTailBlocks  = 200
	sessionNameTimeout       = 30 * time.Second
	sessionNameMinMessageLen = 12
	sessionRecoveryAttempts  = 3
	sessionRecoveryDelay     = 30 * time.Second
)

var (
	sessionSendLocksMu sync.Mutex
	sessionSendLocks   = make(map[string]*sync.Mutex)
	activeTurnsMu      sync.Mutex
	activeTurns        = make(map[string]*activeTurnState)
	// continuationTails 记「这一轮的边界之后，CLI 还在这条流上继续输出」。
	//
	// 起因：Claude CLI 在回合 result 之后会因后台任务回注（task-notification）自己再跑
	// 一整段循环，输出的行实时可见，但实时路径只在 SendMessage 返回时落一次盘，那之后
	// 的续写没有任何写入者。补录走导入器，而导入器每拍都读转录太贵（live-owned 的字节
	// 游标是冻结的，读一次就是从游标到文件尾），所以用这个标记当触发边沿：只有真的
	// 见到「回合已结束却还有事件进来」才去读一次转录。
	continuationTails = make(map[string]bool)
	activeTurnSeq     uint64
)

type activeTurnState struct {
	// id 标识「具体是哪一轮」。取消是异步落地的（ws.go 异步派发，因为 Interrupt
	// 可能阻塞），从用户点到执行可以隔上几百毫秒；这期间同一会话可能已经开了新的
	// 一轮（用户点完停止紧接着发消息）。调用方在收到请求的那一刻就记下当时的 id，
	// 落地时 id 对不上就说明它要停的那一轮已经结束了 —— 直接放弃，别误伤新轮。
	id      uint64
	cancel  context.CancelFunc
	session agenttypes.Session
	// owner 标记这一轮属于谁：workflow 节点回合 = RunflowNode ID，用户直聊 = 空。
	// 共享会话上取消按 owner 钉住——owner 对不上就丢弃，别误伤兄弟节点的在飞回合。
	owner string
}

func getSessionSendLock(sessionKey string) *sync.Mutex {
	sessionSendLocksMu.Lock()
	defer sessionSendLocksMu.Unlock()
	lock := sessionSendLocks[sessionKey]
	if lock == nil {
		lock = &sync.Mutex{}
		sessionSendLocks[sessionKey] = lock
	}
	return lock
}

func activeTurnKey(rootID, sessionKey string) string {
	return rootID + "::" + sessionKey
}

// registerActiveTurn 登记一轮并返回本轮在本进程内唯一的 id。
//
// 返回值必须交给调用方自己的 unregisterActiveTurn：同一个 sessionKey 可能发生
// 重叠 attach（重复子会话、compact 重入、新一轮认领）。只按 key 注销会把别人
// 刚登记的那一轮一起删掉，之后停止按钮再也拿不到 target_turn（active==nil）。
func registerActiveTurn(rootID, sessionKey string, cancel context.CancelFunc, owner string) uint64 {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" || cancel == nil {
		return 0
	}
	activeTurnsMu.Lock()
	activeTurnSeq++
	id := activeTurnSeq
	activeTurns[activeTurnKey(rootID, sessionKey)] = &activeTurnState{id: id, cancel: cancel, owner: owner}
	activeTurnsMu.Unlock()
	return id
}

// ActiveTurnID 返回此刻在跑的那一轮的 id，没有在跑的一轮时返回 0。
//
// 调用方必须在**决定取消的那一刻**同步取证（ws.go 的读循环里），再拿着这个 id
// 去做异步的取消：取消落地时 id 不一致就说明目标轮次已经结束，必须放弃。
func ActiveTurnID(rootID, sessionKey string) uint64 {
	activeTurnsMu.Lock()
	defer activeTurnsMu.Unlock()
	if state := activeTurns[activeTurnKey(rootID, sessionKey)]; state != nil {
		return state.id
	}
	return 0
}

func setActiveTurnSession(rootID, sessionKey string, sess agenttypes.Session) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" || sess == nil {
		return
	}
	activeTurnsMu.Lock()
	state := activeTurns[activeTurnKey(rootID, sessionKey)]
	if state != nil {
		state.session = sess
	}
	activeTurnsMu.Unlock()
}

// unregisterActiveTurn 注销一轮。传入 registerActiveTurn 的返回值时，只删「这一轮」
// 的登记；不传 id 是强制删除（测试夹具/整轮硬清理），生产路径必须传 id。
func unregisterActiveTurn(rootID, sessionKey string, ids ...uint64) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return
	}
	activeTurnsMu.Lock()
	key := activeTurnKey(rootID, sessionKey)
	if len(ids) == 0 {
		delete(activeTurns, key)
	} else if state := activeTurns[key]; state != nil && state.id == ids[0] {
		delete(activeTurns, key)
	}
	activeTurnsMu.Unlock()
}

func getActiveTurn(rootID, sessionKey string) *activeTurnState {
	activeTurnsMu.Lock()
	defer activeTurnsMu.Unlock()
	return activeTurns[activeTurnKey(rootID, sessionKey)]
}

func activeTurnIDOrNil(active *activeTurnState) any {
	if active == nil {
		return "none"
	}
	return active.id
}

// SessionTurnActive lets background orchestration defer while the user is chatting.
// SendMessage's existing per-session lock remains the final serialization guard.
func SessionTurnActive(rootID, sessionKey string) bool {
	return getActiveTurn(rootID, sessionKey) != nil
}

// markSessionContinuationTail 记下「回合边界之后这条流还在输出」，等下一次同步补录。
func markSessionContinuationTail(rootID, sessionKey string) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return
	}
	activeTurnsMu.Lock()
	continuationTails[activeTurnKey(rootID, sessionKey)] = true
	activeTurnsMu.Unlock()
}

// takeSessionContinuationTail 取走标记（取即清除）：补录失败或转录尾部还没收尾时，
// 调用方负责用 markSessionContinuationTail 放回去。
func takeSessionContinuationTail(rootID, sessionKey string) bool {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return false
	}
	activeTurnsMu.Lock()
	defer activeTurnsMu.Unlock()
	key := activeTurnKey(rootID, sessionKey)
	if !continuationTails[key] {
		return false
	}
	delete(continuationTails, key)
	return true
}

func activeOwner(active *activeTurnState) string {
	if active == nil {
		return ""
	}
	return active.owner
}

// ErrHandoffBindingStale 表示旧绑定的迟到动作：绑定已被换绑栅栏挡住，或代次已推进。
var ErrHandoffBindingStale = errors.New("handoff binding is fenced or stale")

type handoffBindingState struct {
	generation int64
	fenced     bool
}

var (
	handoffBindingsMu sync.Mutex
	handoffBindings   = make(map[string]*handoffBindingState)
)

func handoffBindingLocked(rootID, sessionKey string) *handoffBindingState {
	key := activeTurnKey(strings.TrimSpace(rootID), strings.TrimSpace(sessionKey))
	state := handoffBindings[key]
	if state == nil {
		state = &handoffBindingState{generation: 1}
		handoffBindings[key] = state
	}
	return state
}

// HandoffBindingGeneration 返回当前换绑代次。首次接触的绑定从 1 代开始。
func HandoffBindingGeneration(rootID, sessionKey string) int64 {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return 0
	}
	handoffBindingsMu.Lock()
	defer handoffBindingsMu.Unlock()
	return handoffBindingLocked(rootID, sessionKey).generation
}

// HandoffBindingFenced 报告绑定是否已被挡住。
func HandoffBindingFenced(rootID, sessionKey string) bool {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return false
	}
	handoffBindingsMu.Lock()
	defer handoffBindingsMu.Unlock()
	return handoffBindingLocked(rootID, sessionKey).fenced
}

// HandoffFenceBinding 先挡住旧绑定，返回被挡住的代次。挡住期间旧代次的任何动作
// 都会被 HandoffCheckBindingAction 拒绝；只有确认旧写者停写后才能推进代次。
func HandoffFenceBinding(rootID, sessionKey string) int64 {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return 0
	}
	handoffBindingsMu.Lock()
	defer handoffBindingsMu.Unlock()
	state := handoffBindingLocked(rootID, sessionKey)
	state.fenced = true
	return state.generation
}

// HandoffAdvanceBinding 在确认安全后推进代次并解除栅栏；未先挡住时拒绝推进。
func HandoffAdvanceBinding(rootID, sessionKey string) (int64, error) {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return 0, errors.New("root id and session key required")
	}
	handoffBindingsMu.Lock()
	defer handoffBindingsMu.Unlock()
	state := handoffBindingLocked(rootID, sessionKey)
	if !state.fenced {
		return state.generation, errors.New("handoff binding must be fenced before advancing generation")
	}
	state.generation++
	state.fenced = false
	return state.generation, nil
}

// HandoffCheckBindingAction 校验动作携带的代次是否仍是当前活跃绑定。
func HandoffCheckBindingAction(rootID, sessionKey string, generation int64) error {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return ErrHandoffBindingStale
	}
	handoffBindingsMu.Lock()
	defer handoffBindingsMu.Unlock()
	state := handoffBindingLocked(rootID, sessionKey)
	if state.fenced || generation != state.generation {
		return ErrHandoffBindingStale
	}
	return nil
}
