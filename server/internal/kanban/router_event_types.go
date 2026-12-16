package kanban

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Router 持久事件账本（Plan 2026-11-18，R1 T5）。
//
// coordinate 模式里 Router 不再是「留言进来就同步跑一轮」，而是被事件驱动：
// Run 结算/失败、HumanGate 等待、Run 停摆、启动对账都会落一条事件，由 Router
// 消费并决定下一步。事件必须跨进程重启存活，且同一个实例只处理一次——
// 因此账本是 append-only 的唯一键去重 + CAS 领取，而不是内存队列。

type RouterEventKind string

const (
	RouterEventRunSettled       RouterEventKind = "run_settled"
	RouterEventRunFailed        RouterEventKind = "run_failed"
	RouterEventGateWaiting      RouterEventKind = "gate_waiting"
	RouterEventGateDecided      RouterEventKind = "gate_decided"
	RouterEventStepObserved     RouterEventKind = "step_observed"
	RouterEventRunStalled       RouterEventKind = "run_stalled"
	RouterEventStartupReconcile RouterEventKind = "startup_reconcile"
	// S3：直连回合没有 Run，回复行卡在 running 而主会话已空闲。
	RouterEventDirectStalled RouterEventKind = "direct_stalled"
	// 证据门：complete_task 被拒后缺口没有变化时只落一条。直连任务没有 Run，
	// 所以它与 direct_stalled 一样允许 RunID 为空。
	RouterEventCompletionBlocked RouterEventKind = "completion_blocked"
	// 会话回合结算：任务绑定的任何会话（主会话 / 节点会话 / 委派会话）走完一轮
	// 就落一条，由 EndSessionTurn 这个唯一终结器发出。它同样没有 Run。
	RouterEventTurnSettled RouterEventKind = "turn_settled"
	// 任务级巡检（W3）：会话回合在飞却没有产出，或任务写着 running 而底下什么都
	// 没了。两者都没有 Run，由 taskHealthSweep 按 5 分钟桶去重后写入。
	RouterEventTurnStalled RouterEventKind = "turn_stalled"
	// W3：长任务每 30 分钟没有用户可见汇报时的进度探针。
	RouterEventTurnHeartbeat RouterEventKind = "turn_heartbeat"
	RouterEventTaskOrphaned  RouterEventKind = "task_orphaned"
	// 重启恢复（W3）：重启把在飞回合带走之后补发的事件，W3-3 由
	// settleOrphanDirectReplies 写入，Router 据此决定重试或告知用户。
	RouterEventTurnInterrupted RouterEventKind = "turn_interrupted"
	// M3：Worker 通过 `mindfs task escalate` 请求 Router 决策一次越界写。直连
	// 任务没有 Run，因此允许 RunID 为空。
	RouterEventWorkerRequest RouterEventKind = "worker_request"
)

// RouterStepKind 是事件所属 Step 的类型。空值表示旧事件，不参与 Step 投影。
type RouterStepKind string

const (
	RouterStepKindTool  RouterStepKind = "tool"
	RouterStepKindFile  RouterStepKind = "file"
	RouterStepKindGate  RouterStepKind = "gate"
	RouterStepKindReply RouterStepKind = "reply"
)

func knownRouterStepKind(kind RouterStepKind) bool {
	switch kind {
	case RouterStepKindTool, RouterStepKindFile, RouterStepKindGate, RouterStepKindReply:
		return true
	default:
		return false
	}
}

const (
	RouterEventPending = "pending"
	RouterEventClaimed = "claimed"
	RouterEventDone    = "done"
	RouterEventFailed  = "failed"
	RouterEventSkipped = "skipped"
)

// RouterEventMaxPayloadBytes 是 PayloadJSON 的硬上限。超过直接拒绝，不做
// 截断后静默写入——账本里宁可缺一条事件，也不能留一条骗人的摘要。
// 16 KiB 给 turn_settled 的完整报告摘录留出空间（中文 4000 字约 12 KiB）。
const RouterEventMaxPayloadBytes = 16384

// routerEventStallBucket 是 run_stalled 的去重时间桶：同一 Run 在同一个
// 5 分钟窗口内只产生一条停摆事件。
const routerEventStallBucket = 5 * time.Minute

// routerEventPruneLimit 是单次回收的行数上限。分批是为了不长事务锁表；
// 这个数只是「一拍删多少」，不是保留期。
const routerEventPruneLimit = 200

// RouterEvent 是一行持久事件。字段与 schema 一一对应；时间一律 UTC。
type RouterEvent struct {
	ID               string // newID("revt")
	RootID           string
	TaskID           string
	RunID            string // 关联 WorkflowRun；startup_reconcile 也必须有
	Kind             RouterEventKind
	InstanceKey      string // 事件实例稳定标识（见 RouterEventInstanceKey）
	UniqueKey        string // taskID\x00runID\x00kind\x00InstanceKey
	UserActivityID   string // originating user activity
	TurnID           string // 确定性 turn 标识（同一实例稳定）
	ParentTurnID     string // 可选：父 Agent Turn；空表示根，未知父不报错也不补造
	ChainDepth       int    // 原始留言链深度，入口留言=0
	SourceDecisionID string // 产生该事件的 Router 决策（可空）
	Attempt          int    // gate/stall 相关 attempt，其他为 0
	EventSchema      string
	Category         string
	Subtype          string
	ParentEventID    string
	NodeID           string
	ExecutionSegment string
	Agent            string
	Harness          string
	Model            string
	Trigger          string
	Purpose          string
	Summary          string
	ArtifactRef      string
	PayloadJSON      string         // 有界 JSON，不放大转录/文件/密钥
	StepID           string         // 稳定 Step 身份；旧事件为空
	StepKind         RouterStepKind // tool/file/gate/reply；旧事件为空
	StepSeq          int            // 展示顺序；<=0 表示未提供
	Status           string
	ClaimedBy        string
	ClaimedAt        time.Time
	CompletedAt      time.Time
	LastError        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// RouterEventUniqueKey 是账本的幂等键。kind 与 InstanceKey 都进键：同一个 Run
// 的 settled 与 failed 是两条独立事实，不同 gate attempt 也是。
func RouterEventUniqueKey(taskID, runID string, kind RouterEventKind, instanceKey string) string {
	return taskID + "\x00" + runID + "\x00" + string(kind) + "\x00" + instanceKey
}

// RouterEventInstanceKey 按事件类型计算实例键。T6 的事件生产端直接复用这里，
// 保证「生产者算出来的实例」与「账本去重用的实例」是同一套规则：
//
//   - run_settled / startup_reconcile: RunID
//   - run_failed: RunID；attempt > 1 时是 RunID + ":a<attempt>"。attempt 在这里
//     是「第几波失败」（本 Run 已落库的最大节点 attempt）：监管重试把节点重开成
//     attempt N 之后，第二次失败必须是新实例，否则同一 Run 的后续失败被永久去重，
//     Router 收不到、每节点重试预算也用不上。
//   - gate_waiting: nodeRunID + ":" + attempt
//   - run_stalled: RunID + ":" + UTC unix/300（5 分钟桶）
func RouterEventInstanceKey(kind RouterEventKind, runID, nodeRunID string, attempt int, at time.Time) (string, error) {
	runID = strings.TrimSpace(runID)
	switch kind {
	case RouterEventRunSettled, RouterEventStartupReconcile:
		if runID == "" {
			return "", fmt.Errorf("router event %s requires a run id", kind)
		}
		return runID, nil
	case RouterEventGateDecided:
		nodeRunID = strings.TrimSpace(nodeRunID)
		if runID == "" || nodeRunID == "" {
			return "", errors.New("router event gate_decided requires run and node run ids")
		}
		return nodeRunID, nil
	case RouterEventRunFailed:
		if runID == "" {
			return "", fmt.Errorf("router event %s requires a run id", kind)
		}
		if attempt > 1 {
			return runID + ":a" + strconv.Itoa(attempt), nil
		}
		return runID, nil
	case RouterEventGateWaiting:
		nodeRunID = strings.TrimSpace(nodeRunID)
		if nodeRunID == "" {
			return "", errors.New("router event gate_waiting requires a node run id")
		}
		if attempt < 0 {
			return "", fmt.Errorf("router event gate_waiting attempt %d must be >= 0", attempt)
		}
		return nodeRunID + ":" + strconv.Itoa(attempt), nil
	case RouterEventRunStalled:
		if runID == "" {
			return "", errors.New("router event run_stalled requires a run id")
		}
		if at.IsZero() {
			return "", errors.New("router event run_stalled requires a timestamp")
		}
		bucket := at.UTC().Unix() / int64(routerEventStallBucket/time.Second)
		return runID + ":" + strconv.FormatInt(bucket, 10), nil
	case RouterEventDirectStalled:
		// 实例键按活动 ID 而不是 Run：这条事件本来就没有 Run。
		return "", errors.New("router event direct_stalled uses RouterEventDirectInstanceKey")
	case RouterEventCompletionBlocked:
		// 实例键还要带上缺口哈希，签名里没有这个维度：由生产端直接算。
		return "", errors.New("router event completion_blocked uses RouterEventCompletionInstanceKey")
	case RouterEventTurnSettled:
		// 实例键是会话回合 id，签名里没有这个维度。
		return "", errors.New("router event turn_settled uses RouterEventTurnInstanceKey")
	case RouterEventStepObserved:
		nodeRunID = strings.TrimSpace(nodeRunID)
		if runID == "" || nodeRunID == "" {
			return "", errors.New("router event step_observed requires run and Step identity")
		}
		return nodeRunID, nil
	case RouterEventTurnStalled, RouterEventTaskOrphaned, RouterEventTurnHeartbeat:
		// 实例键按任务/回复 + 5 分钟桶，签名里没有这个维度。
		return "", errors.New("router event health kinds use routerEventHealthInstanceKey")
	case RouterEventTurnInterrupted:
		// 实例键按回复行，签名里没有这个维度。
		return "", errors.New("router event turn_interrupted uses routerEventInterruptInstanceKey")
	case RouterEventWorkerRequest:
		// 实例键按请求 id，签名里没有这个维度。
		return "", errors.New("router event worker_request uses RouterEventWorkerRequestInstanceKey")
	default:
		return "", fmt.Errorf("unknown router event kind %q", kind)
	}
}

// knownRouterEventKind 报告 kind 是否是本版认识的事件类型。
func knownRouterEventKind(kind RouterEventKind) bool {
	switch kind {
	case RouterEventRunSettled, RouterEventRunFailed, RouterEventGateWaiting, RouterEventGateDecided, RouterEventStepObserved,
		RouterEventRunStalled, RouterEventStartupReconcile, RouterEventDirectStalled,
		RouterEventCompletionBlocked, RouterEventTurnSettled,
		RouterEventTurnStalled, RouterEventTaskOrphaned, RouterEventTurnHeartbeat, RouterEventTurnInterrupted,
		RouterEventWorkerRequest:
		return true
	default:
		return false
	}
}

// knownRouterEventStatus 报告状态是否是账本里出现过的合法值。
func knownRouterEventStatus(status string) bool {
	switch status {
	case RouterEventPending, RouterEventClaimed, RouterEventDone, RouterEventFailed, RouterEventSkipped:
		return true
	default:
		return false
	}
}
