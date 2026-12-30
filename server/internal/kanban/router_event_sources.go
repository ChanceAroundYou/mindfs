package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Router 生命周期事件的生产端（Plan 2026-11-18，R1 T6）。事件只来自权威持久化
// 状态：结算/失败/等待/停摆都能被扫描从 Task/Run/RunflowNode 重新算出来，所以进程
// 死在「状态已落库、事件未写」的窗口里也不会漏事件；内存回调只是加速器。

const (
	// routerEventStallMinRuntime 是「运行中且已启动 ≥ 该时长」的门槛；正常长回合
	// 不按耗时判失败，它只是必要条件。
	routerEventStallMinRuntime = 60 * time.Second
	// routerEventStallConfirmGap 是两次 inactive 观测的最小间隔（生产扫描 30s 一轮）。
	routerEventStallConfirmGap = 30 * time.Second
	// routerEventNodesLimit 限制 payload 里的节点数，保证单条事件有界。
	routerEventNodesLimit = 64
	// routerEventChainWalkLimit 限制留言链回溯深度。
	routerEventChainWalkLimit = 32
)

// RouterEventScanResult 是扫描产出：Produced 只含本次新建（被去重的不算），
// Notes 记录被跳过的 run 及原因。
type RouterEventScanResult struct {
	Produced []RouterEvent
	Notes    []string
}

// routerEventOrigin 是 Router-owned 判定结果；不满足时 owned=false，reason 说明原因。
type routerEventOrigin struct {
	owned          bool
	userActivityID string
	decisionID     string
	reason         string
}

// routerEventStallObservations 记录「上次看到该 RunflowNode 会话 inactive」的时间。
// 它是探针的实时观测而非权威状态，写进任何表都会违反「扫描不得改权威状态」；
// Service 结构体又不在本任务可改文件里，所以按 Service 实例分组放进程内。不跨
// 进程宣称 durable：重启后需重新观测两轮，方向保守。
var routerEventStallObservations = struct {
	sync.Mutex
	seen map[*Service]map[string]time.Time
}{seen: map[*Service]map[string]time.Time{}}

// ScanRouterEventSources 以权威持久化状态为唯一事实来源：遍历该 root 下的 Run，
// 判定终态、gate waiting、stall 并幂等 InsertEvent；不读内存回调、不推进游标、
// 不改 Task/Run/RunflowNode/Activity。now 由调用方注入（测试假时钟 / T7 每 30s）。
// 同一 now 区间重复调用只产生首次那一组事件。
func (s *Service) ScanRouterEventSources(ctx context.Context, rootID string, now time.Time) (RouterEventScanResult, error) {
	result := RouterEventScanResult{Produced: []RouterEvent{}}
	if s == nil {
		return result, errors.New("kanban service not configured")
	}
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return result, errors.New("root id required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	store, err := s.taskStore(rootID)
	if err != nil {
		return result, err
	}
	// legacy_import Run 也取出来，但只记 Note 不判定：Notes 需要说明它们为什么
	// 不产事件，而 SQL 直接过滤掉会让「跳过」变成「不存在」。
	rows, err := store.db.QueryContext(ctx, `
SELECT r.id FROM runflows r JOIN tasks t ON t.id = r.task_id
WHERE t.root_id = ? ORDER BY r.created_at ASC, r.id ASC`, rootID)
	if err != nil {
		return result, err
	}
	var runIDs []string
	for rows.Next() {
		var runID string
		if err := rows.Scan(&runID); err != nil {
			rows.Close()
			return result, err
		}
		runIDs = append(runIDs, runID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return result, err
	}

	running := map[string]bool{}
	for _, runID := range runIDs {
		run, err := store.RunflowByID(ctx, runID)
		if err != nil {
			return result, err
		}
		task, err := store.GetTask(ctx, run.TaskID)
		if err != nil {
			return result, err
		}
		if strings.TrimSpace(task.ArchivedAt) != "" {
			result.Notes = append(result.Notes, fmt.Sprintf("run %s (task %s): skipped, task archived", run.ID, run.TaskID))
			continue
		}
		origin, err := s.routerEventOriginForRun(ctx, store, run)
		if err != nil {
			return result, err
		}
		if !origin.owned {
			result.Notes = append(result.Notes, fmt.Sprintf("run %s (task %s): skipped, %s", run.ID, run.TaskID, origin.reason))
			continue
		}
		produced, notes, err := s.scanRouterEventsForRun(ctx, store, task, run, origin, now, running)
		if err != nil {
			return result, err
		}
		result.Produced = append(result.Produced, produced...)
		result.Notes = append(result.Notes, notes...)
	}
	s.pruneRouterStallObservations(running)
	return result, nil
}

// routerEventEnvelopeSchema 与 category 是本版事件信封的固定标识；subtype 取 kind。
// 旧事件这两列为空时仍按原样读取，不回填历史行。
const (
	routerEventEnvelopeSchema   = "router.event/v1"
	routerEventEnvelopeCategory = "lifecycle"
	routerEventArtifactSession  = "session:"
)

// applyRouterEventEnvelope 把现有信封字段接到权威事件来源：kind 决定 schema/subtype，
// RunflowNode 决定节点执行档；没有权威 RunflowNode 时节点字段留空，不从文本猜测。
func applyRouterEventEnvelope(ev *RouterEvent, kind RouterEventKind, node *RunflowNode) {
	ev.EventSchema = routerEventEnvelopeSchema
	ev.Category = routerEventEnvelopeCategory
	ev.Subtype = string(kind)
	if node == nil {
		return
	}
	ev.NodeID = strings.TrimSpace(node.NodeID)
	ev.ExecutionSegment = ev.NodeID
	ev.Agent = strings.TrimSpace(node.Agent)
	ev.Model = strings.TrimSpace(node.Model)
	parts := []string{string(kind)}
	if ev.NodeID != "" {
		parts = append(parts, ev.NodeID)
	}
	if status := strings.TrimSpace(node.Status); status != "" {
		parts = append(parts, status)
	}
	ev.Summary = strings.Join(parts, " ")
	if key := strings.TrimSpace(node.SessionKey); key != "" {
		ev.ArtifactRef = routerEventArtifactSession + key
	}
}

// routerEventRunflowNodeForSession 给结算回合找权威节点执行档：只有 RunflowNode 自己绑定
// 的会话才算节点归属；Run 共享会话没有唯一节点，宁可不填。
func routerEventRunflowNodeForSession(ctx context.Context, store *TaskStore, runID, sessionKey string) (*RunflowNode, error) {
	runID, sessionKey = strings.TrimSpace(runID), strings.TrimSpace(sessionKey)
	if runID == "" || sessionKey == "" {
		return nil, nil
	}
	sharedKey, err := store.RunflowSessionKey(ctx, runID)
	if err != nil && !errors.Is(err, ErrRunflowNotFound) {
		return nil, err
	}
	if sharedKey != "" && sharedKey == sessionKey {
		return nil, nil
	}
	runs, err := store.ListRunflowNodes(ctx, runID)
	if err != nil {
		return nil, err
	}
	var picked *RunflowNode
	for i := range runs {
		if runs[i].SessionKey != sessionKey {
			continue
		}
		// 唯一 Node 模型下每个节点只有一行；首个命中即权威（会话绑定唯一）。
		if picked == nil {
			picked = &runs[i]
		}
	}
	return picked, nil
}

// routerEventFailedRunflowNode 给 run_failed 选择最近一次失败节点；没有持久化 RunflowNode
// 时返回 nil，事件仍按 Run 级别结算。唯一 Node 模型下取 FinishedAt 最新的一行（同刻按 ID）。
func routerEventFailedRunflowNode(runflowNodes []RunflowNode) *RunflowNode {
	var picked *RunflowNode
	for i := range runflowNodes {
		if runflowNodes[i].Status != RunflowNodeFail {
			continue
		}
		if picked == nil || runflowNodes[i].FinishedAt.After(picked.FinishedAt) ||
			(runflowNodes[i].FinishedAt.Equal(picked.FinishedAt) && runflowNodes[i].ID > picked.ID) {
			picked = &runflowNodes[i]
		}
	}
	return picked
}

func (s *Service) scanRouterEventsForRun(ctx context.Context, store *TaskStore, task Task, run *Runflow, origin routerEventOrigin, now time.Time, running map[string]bool) ([]RouterEvent, []string, error) {
	var produced []RouterEvent
	appendInserted := func(ev RouterEvent, inserted bool) {
		if inserted {
			produced = append(produced, ev)
		}
	}

	projected := ProjectStatusFromRun(run)
	kind := s.routerEventTerminalKind(ctx, store, task, run)
	runflowNodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return nil, nil, err
	}
	if kind != "" {
		wave, failedNode, err := routerEventInstanceWave(ctx, store, run.ID, kind, runflowNodes)
		if err != nil {
			return nil, nil, err
		}
		instanceKey, err := RouterEventInstanceKey(kind, run.ID, "", wave, now)
		if err == nil && kind == RouterEventRunSettled {
			instanceKey, err = routerSettlementInstance(ctx, store, run, runflowNodes)
		}
		if err != nil {
			return nil, nil, err
		}
		ev, inserted, err := s.insertRouterEventForRun(ctx, store, task, run, origin, kind, instanceKey, 0, nil, "", now, failedNode)
		if err != nil {
			return nil, nil, err
		}
		appendInserted(ev, inserted)
	}

	if kind != "" || projected == StatusCancelled || task.Status == StatusCancelled {
		// 已结算/失败/取消的 Run 不再判 gate/stall；cancelled 不产任何事件。
		return produced, nil, nil
	}

	for _, nr := range runflowNodes {
		switch {
		case nr.Status == RunflowNodePending && workflowNodeAwaitingUser(nr.PendingReason):
			node, ok := workflowNodeByID(run.Graph, nr.NodeID)
			if !ok || node.Kind != NodeKindHumanGate {
				continue
			}
			// 唯一 Node 模型：等待实例的 seq = execution_gen + 1（每次原地重开都 bump，
			// 升级前首等 attempt=1 与 gen=0+1 同值，旧事件自然去重）。
			seq := int(nr.ExecutionGen) + 1
			instanceKey, err := RouterEventInstanceKey(RouterEventGateWaiting, run.ID, nr.ID, seq, now)
			if err != nil {
				return nil, nil, err
			}
			extra := map[string]any{"node_id": node.ID, "node_run_id": nr.ID, "execution_gen": nr.ExecutionGen}
			// G-UJ（原 G-TB）：gate Step 身份 = RouterEventInstanceKey（node run + seq），
			// 与扫描时刻和 payload 文本无关；同一 gate 的不同等待实例是不同 Step。
			ev, inserted, err := s.insertRouterEventForRunWithStep(ctx, store, task, run, origin, RouterEventGateWaiting, instanceKey, 0, extra, "", now, instanceKey, RouterStepKindGate, seq, &nr)
			if err != nil {
				return nil, nil, err
			}
			appendInserted(ev, inserted)
		case nr.Status == RunflowNodeRunning:
			running[nr.ID] = true
			if !s.sessionProbeConfigured() {
				continue
			}
			if strings.TrimSpace(nr.SessionKey) == "" || nr.StartedAt.IsZero() {
				// 没有会话或没有启动时间：不是「明确证据」，绝不宣告停摆。
				continue
			}
			if s.sessionRunning(nr.SessionKey) {
				s.clearRouterStallObservation(nr.ID)
				continue
			}
			if now.Sub(nr.StartedAt) < routerEventStallMinRuntime {
				continue
			}
			if !s.confirmRouterStallObservation(nr.ID, now) {
				continue
			}
			// run_stalled 的实例键按 5 分钟桶，seq 不参与；新事件投递计数从 0 起。
			instanceKey, err := RouterEventInstanceKey(RouterEventRunStalled, run.ID, nr.ID, 0, now)
			if err != nil {
				return nil, nil, err
			}
			extra := map[string]any{"node_id": nr.NodeID, "node_run_id": nr.ID, "execution_gen": nr.ExecutionGen, "started_at": nr.StartedAt.UTC().Format(routerTimeLayout)}
			ev, inserted, err := s.insertRouterEventForRun(ctx, store, task, run, origin, RouterEventRunStalled, instanceKey, 0, extra, "", now, &nr)
			if err != nil {
				return nil, nil, err
			}
			appendInserted(ev, inserted)
		}
	}
	return produced, nil, nil
}

// routerEventTerminalKind 判定 Run 是否已进入可汇报终态。Run 投影是首选事实；
// 任务状态只在「该 Run 仍是任务当前绑定 Run」时补充解释操作员 Complete/Fail
// 的终态（那条路径不重写投影）。旧 Run 只按自己的投影判定，不借用新回合状态。
func (s *Service) routerEventTerminalKind(ctx context.Context, store *TaskStore, task Task, run *Runflow) RouterEventKind {
	switch ProjectStatusFromRun(run) {
	case StatusSuccess:
		return RouterEventRunSettled
	case runflowStateFailed:
		return RouterEventRunFailed
	case StatusCancelled:
		return ""
	}
	if task.Status == StatusCancelled {
		return ""
	}
	engine, err := taskEngineOf(ctx, store.db, run.TaskID)
	if err != nil || engine.Engine != EngineWorkflow || engine.RunflowID != run.ID {
		return ""
	}
	// 操作员的 Fail 动词写 cancelled（RunFailed 由操作员路径 emitOperatorOutcome
	// 发出）；扫描路径只认 Run 投影与 success。
	if task.Status == StatusSuccess {
		return RouterEventRunSettled
	}
	return ""
}

// 只有实际失败的执行才推进故障波次；其它并行节点的领取、重排和成功不构成新故障。
// Count persisted failures, not the highest generation of a sibling. Starting
// or resolving another node must not change the identity of the last failure.
//
// 唯一 Node 模型下兜底波次 = 节点行 execution_gen+1：监管重试就地重排（gen 递增）
// 之后第二次失败必然是新实例。主路径数账本 NodeFailed 事件，不受节点行影响。
func routerEventInstanceWave(ctx context.Context, store *TaskStore, runID string, kind RouterEventKind, nodes []RunflowNode) (int, *RunflowNode, error) {
	if kind != RouterEventRunFailed {
		return 0, nil, nil
	}
	var wave int
	var id string
	err := store.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE((SELECT node_run_id FROM runflow_events WHERE run_id=?1 AND type=?2 ORDER BY seq DESC LIMIT 1),'') FROM runflow_events WHERE run_id=?1 AND type=?2`, runID, WorkflowEventNodeFailed).Scan(&wave, &id)
	if err != nil {
		return 0, nil, err
	}
	if nodes == nil {
		nodes, err = store.ListRunflowNodes(ctx, runID)
		if err != nil {
			return 0, nil, err
		}
	}
	if wave == 0 {
		// Historical runs may only have node rows and no failure ledger.
		for _, n := range nodes {
			if n.Status == RunflowNodeFail {
				wave = max(wave, int(n.ExecutionGen)+1)
			}
		}
	} else {
		for i := range nodes {
			if nodes[i].ID == id && nodes[i].Status == RunflowNodeFail {
				return wave, &nodes[i], nil
			}
		}
	}
	return wave, routerEventFailedRunflowNode(nodes), nil
}

// routerEventOriginForRun 是 Router-owned 判据的唯一口径：非 legacy_import，
// 且该 Run 在启动账本里有登记（router_launch_effects.run_id；结构化启动在登记
// 时就写入确定性 run_id，不存在「Run 已建、账本未记」的窗口）。
//
// 兼容（旧运行时，G-WTQ 已退役）：账本查不到时回退旧口径——存在一条绑定该
// Run、带 router_decision_id 的活动行。新运行时不再创建这种行，回退只会命中
// 历史 Run 或账本之前的崩溃窗口。
func (s *Service) routerEventOriginForRun(ctx context.Context, store *TaskStore, run *Runflow) (routerEventOrigin, error) {
	if run.TriggeredBy == WorkflowTriggeredByLegacyImport {
		return routerEventOrigin{reason: "triggered_by=legacy_import"}, nil
	}
	userActivityID := strings.TrimSpace(run.ActivityID)
	routerStore := NewRouterStore(store.db)
	effect, err := routerStore.LaunchEffectByRun(ctx, run.ID)
	if err == nil && effect != nil {
		return routerEventOrigin{owned: true, userActivityID: userActivityID, decisionID: effect.DecisionID}, nil
	}
	if err != nil && !errors.Is(err, ErrRouterLaunchEffectNotFound) {
		return routerEventOrigin{}, err
	}
	var replyToID, decisionID string
	err = store.db.QueryRowContext(ctx, `
SELECT reply_to_id, router_decision_id FROM task_activities
WHERE task_id = ? AND run_id = ? AND router_decision_id <> ''
ORDER BY created_at ASC, id ASC LIMIT 1`, run.TaskID, run.ID).Scan(&replyToID, &decisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return routerEventOrigin{reason: "no router decision owns this run (explicit dispatch)"}, nil
	}
	if err != nil {
		return routerEventOrigin{}, err
	}
	if userActivityID == "" {
		userActivityID = strings.TrimSpace(replyToID)
	}
	return routerEventOrigin{owned: true, userActivityID: userActivityID, decisionID: decisionID}, nil
}

// insertRouterEventForRun 组装并插入一条事件。inserted=false 是正常去重。
// 未指定 Step 的调用方（含旧事件形态）保持原样。
func (s *Service) insertRouterEventForRun(ctx context.Context, store *TaskStore, task Task, run *Runflow, origin routerEventOrigin, kind RouterEventKind, instanceKey string, attempt int, extra map[string]any, turnID string, now time.Time, node ...*RunflowNode) (RouterEvent, bool, error) {
	return s.insertRouterEventForRunWithStep(ctx, store, task, run, origin, kind, instanceKey, attempt, extra, turnID, now, "", "", 0, node...)
}

// confirmRouterStallObservation 记录一次 inactive 观测；与上一次相隔 ≥30s 时返回
// true 并开启新的观测窗口。同一 now 重复调用仍返回 false（幂等）。
func (s *Service) confirmRouterStallObservation(runflowNodeID string, now time.Time) bool {
	routerEventStallObservations.Lock()
	defer routerEventStallObservations.Unlock()
	perService := routerEventStallObservations.seen[s]
	if perService == nil {
		perService = map[string]time.Time{}
		routerEventStallObservations.seen[s] = perService
	}
	first, ok := perService[runflowNodeID]
	if ok && now.Sub(first) >= routerEventStallConfirmGap {
		perService[runflowNodeID] = now
		return true
	}
	if !ok {
		perService[runflowNodeID] = now
	}
	return false
}

func (s *Service) clearRouterStallObservation(runflowNodeID string) {
	routerEventStallObservations.Lock()
	defer routerEventStallObservations.Unlock()
	if perService := routerEventStallObservations.seen[s]; perService != nil {
		delete(perService, runflowNodeID)
	}
}

// pruneRouterStallObservations 丢掉已不在运行的 RunflowNode 的观测，避免登记表随
// 历史节点无限增长。
func (s *Service) pruneRouterStallObservations(running map[string]bool) {
	routerEventStallObservations.Lock()
	defer routerEventStallObservations.Unlock()
	perService := routerEventStallObservations.seen[s]
	if perService == nil {
		return
	}
	for runflowNodeID := range perService {
		if !running[runflowNodeID] {
			delete(perService, runflowNodeID)
		}
	}
	if len(perService) == 0 {
		delete(routerEventStallObservations.seen, s)
	}
}
