package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// 任务级巡检（Plan 2026-11-22 W3-2）。
//
// 既有监管只会在**事件**上被唤醒：Run 结算/失败、gate 等待、会话探针空闲停摆。
// 三种现场它完全看不见 ——
//   - 回合在飞但一个字节都不吐（挂死的 CLI，探针照样报「在跑」）；
//   - 任务写着 running 而底下什么都没了（重启/崩溃留下的孤儿，没有任何事件）；
//   - waiting_user 却有会话在跑（不该静默，但也不必报事件）。
//
// 所以要有**一拍一次**的巡检：只读非终态任务，分类后只把可行动的两类写成事件。
// 巡检本身不结算、不重试：动作仍归 Router（supervision.mode=on 时）。
// 唯一例外是 waiting_busy：任务头已经落到待处理、而绑定会话/节点确实还在跑时，
// 巡检把它纠回 running（只改任务头，不发事件也不决策）。

const (
	// taskHealthStallAfter 是「在飞但没有任何产出」的停滞阈值。取 10 分钟：
	// 单次长工具调用（编译、整包测试）常见 3–8 分钟，10 分钟才把「慢」与「卡死」
	// 分开；计划里「停滞发现 ≤10 min」也是这个数。
	taskHealthStallAfter = 10 * time.Minute
	// taskHealthHeartbeatAfter 是长任务没有用户可见汇报时的固定探针间隔。
	taskHealthHeartbeatAfter = 30 * time.Minute
	// taskHealthBucket 是实例键的时间桶：同一现场 5 分钟内只报一条，避免每一拍
	// 都唤醒 Router。
	taskHealthBucket = 5 * time.Minute
	// taskHealthSweepLimit 限制单拍巡检的任务数（有界查询，见计划「事件风暴」风险）。
	taskHealthSweepLimit = 64
)

// taskHealth 是巡检分类。只有 stalled_turn / orphaned 会产事件。
type taskHealth string

const (
	taskHealthHealthy      taskHealth = "healthy"
	taskHealthStalledTurn  taskHealth = "stalled_turn"
	taskHealthOrphaned     taskHealth = "orphaned"
	taskHealthWaitingBusy  taskHealth = "waiting_busy"
	taskHealthHeartbeatDue taskHealth = "heartbeat_due"
)

type taskHealthHeartbeat struct {
	ActivityID string
	RunID      string
	SessionKey string
	StartedAt  time.Time
}

// taskHealthReply 是仍 pending/running 的回复行，附带该会话的输出水位。
type taskHealthReply struct {
	ActivityID  string
	SessionKey  string
	CreatedAt   time.Time
	LastOutput  time.Time
	OutputKnown bool
}

// taskHealthInput 是判定所需的全部事实。判定是纯函数，取证留给巡检。
type taskHealthInput struct {
	Status                string
	Now                   time.Time
	Replies               []taskHealthReply
	OpenNodes             bool
	SessionLive           bool
	Heartbeat             *taskHealthHeartbeat
	LastReportAt          time.Time
	LastHeartbeatAt       time.Time
	LastHeartbeatEvidence string
}

func heartbeatAnchor(in taskHealthInput) time.Time {
	if in.Heartbeat == nil {
		return time.Time{}
	}
	anchor := in.Heartbeat.StartedAt
	if in.LastReportAt.After(anchor) {
		anchor = in.LastReportAt
	}
	if in.LastHeartbeatAt.After(anchor) {
		anchor = in.LastHeartbeatAt
	}
	return anchor
}

// classifyTaskHealth 把现场分成四类。
//
// 停滞只看水位，不看会话探针：探针回答的是「进程还在不在回包」，挂死的 CLI 会
// 一直回包。水位未知（刚重启、本进程没见过帧）一律当健康 —— 把未知当停滞，
// 每次重启都会给每个在跑的回合记一次假卡死。
// hasFreshReply 报告是否有一条「还在产出」的回复行：水位未知（刚重启）或水位
// 在停滞阈值内都算活着；只有水位明确且超过阈值才算停住。pending 任务的等待是否
// 「还在忙」以此为准——一条又旧又死的水位不代表还有人在等。
func hasFreshReply(in taskHealthInput) bool {
	for _, reply := range in.Replies {
		if !reply.OutputKnown {
			return true
		}
		if in.Now.Sub(reply.LastOutput) < taskHealthStallAfter {
			return true
		}
	}
	return false
}

func classifyTaskHealth(in taskHealthInput) taskHealth {
	if isTerminalStatus(strings.TrimSpace(in.Status)) {
		return taskHealthHealthy
	}
	live := in.SessionLive || hasFreshReply(in)
	switch strings.TrimSpace(in.Status) {
	case StatusRunning:
		if len(in.Replies) == 0 {
			// 没有回复行也没有 open 节点/活会话：任务只是一个写着 running 的空壳。
			if in.OpenNodes || in.SessionLive {
				if in.SessionLive && in.Heartbeat != nil && (in.Heartbeat.ActivityID != "" || in.Heartbeat.SessionKey != "") {
					if taskHealthHeartbeatReady(in) {
						return taskHealthHeartbeatDue
					}
				}
				return taskHealthHealthy
			}
			return taskHealthOrphaned
		}
		for _, reply := range in.Replies {
			if !reply.OutputKnown {
				continue
			}
			if in.Now.Sub(reply.LastOutput) >= taskHealthStallAfter {
				return taskHealthStalledTurn
			}
		}
		if taskHealthHeartbeatReady(in) {
			return taskHealthHeartbeatDue
		}
		return taskHealthHealthy
	case StatusPending:
		// pending（含停在等待上的行）：会话还在回包就是「在等但不算卡死」。
		if live {
			return taskHealthWaitingBusy
		}
		return taskHealthHealthy
	default:
		return taskHealthHealthy
	}
}

// taskHealthTask 是巡检读出来的任务行（只取判定要用的字段）。
type taskHealthTask struct {
	ID             string
	Status         string
	MainSessionKey string
}

// taskHealthSweep 跑一拍巡检。返回本拍真正写入的事件（重复的实例键不算）。
func (s *Service) taskHealthSweep(ctx context.Context, rootID string, now time.Time) ([]RouterEvent, error) {
	if s == nil {
		return nil, nil
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tasks, err := listTaskHealthCandidates(ctx, store, rootID)
	if err != nil {
		return nil, err
	}
	routerStore := NewRouterStore(store.db)
	var produced []RouterEvent
	for _, task := range tasks {
		in, err := s.taskHealthInputFor(ctx, store, rootID, task, now)
		if err != nil {
			// 单个任务取证失败不影响其他任务：下一拍照样会再看一次。
			continue
		}
		var kind RouterEventKind
		payload := map[string]any{"task_id": task.ID, "status": task.Status, "session_key": task.MainSessionKey}
		switch classifyTaskHealth(in) {
		case taskHealthWaitingBusy:
			// 任务头已经落到待处理，但绑定会话/在跑节点其实还在干活：巡检把
			// 任务头纠回 running。这是唯一由巡检直接改任务状态的分支 —— 它不
			// 产生事件、不替代 Router 的决策，只让看板不再说谎。
			if s.taskRuntimeLive(ctx, store, task.ID, "") {
				s.markTaskRuntimeRunning(ctx, store, task.ID)
			}
			// 现场已恢复：清掉上一轮停摆的退避，下一次中断重新从基础间隔开始。
			_ = routerStore.clearRouterHealthProbesForTask(ctx, rootID, task.ID)
			continue
		case taskHealthStalledTurn:
			kind = RouterEventTurnStalled
			stale := stalestReply(in.Replies, now)
			payload["activity_id"] = stale.ActivityID
			payload["session_key"] = stale.SessionKey
			payload["since"] = stale.CreatedAt.UTC().Format(routerTimeLayout)
			payload["last_output_at"] = stale.LastOutput.UTC().Format(routerTimeLayout)
			payload["stalled_for_ms"] = now.Sub(stale.LastOutput).Milliseconds()
			payload["replying"] = in.SessionLive
		case taskHealthOrphaned:
			kind = RouterEventTaskOrphaned
			payload["open_nodes"] = false
		case taskHealthHeartbeatDue:
			kind = RouterEventTurnHeartbeat
			payload["evidence_fingerprint"] = taskHealthEvidenceFingerprint(in)
			if in.Heartbeat != nil {
				if in.Heartbeat.ActivityID != "" {
					payload["activity_id"] = in.Heartbeat.ActivityID
				}
				if in.Heartbeat.RunID != "" {
					payload["run_id"] = in.Heartbeat.RunID
				}
				payload["session_key"] = in.Heartbeat.SessionKey
				payload["since"] = heartbeatAnchor(in).UTC().Format(routerTimeLayout)
				payload["running_for_ms"] = in.Now.Sub(in.Heartbeat.StartedAt).Milliseconds()
			}
			if !in.LastReportAt.IsZero() {
				payload["last_report_at"] = in.LastReportAt.UTC().Format(routerTimeLayout)
			}
		default:
			// 健康/终态/水位未知：停摆现场已解除（或从来不是可证实的停摆），
			// 清掉退避，避免下一次独立中断被旧的退避窗口推迟。
			_ = routerStore.clearRouterHealthProbesForTask(ctx, rootID, task.ID)
			continue
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			continue
		}
		ref := task.ID
		if activityID, _ := payload["activity_id"].(string); strings.TrimSpace(activityID) != "" {
			ref = activityID
		}
		if runID, _ := payload["run_id"].(string); strings.TrimSpace(runID) != "" {
			ref = runID
		}
		// 巡检事件是「只读核查」的投影：同一中断按持久化退避重复核查，不每拍
		// 都写一条新状态。心跳有自己的固定锚点，不参与退避。
		var probe routerProbeState
		probeGated := kind == RouterEventTurnStalled || kind == RouterEventTaskOrphaned
		if probeGated {
			state, due, err := routerStore.routerProbeDue(ctx, rootID, routerProbeKeyHealth(kind, ref), now)
			if err != nil {
				return produced, err
			}
			if !due {
				continue
			}
			state.TaskID = task.ID
			state.Kind = string(kind)
			state.TargetRef = ref
			probe = state
		}
		instanceKey := routerEventHealthInstanceKey(kind, ref, now)
		if kind == RouterEventTurnHeartbeat {
			instanceKey = routerEventHeartbeatInstanceKey(kind, ref, heartbeatAnchor(in))
		}
		runID, _ := payload["run_id"].(string)
		event, inserted, err := routerStore.InsertEvent(ctx, RouterEvent{
			RootID:      rootID,
			TaskID:      task.ID,
			RunID:       strings.TrimSpace(runID),
			Kind:        kind,
			InstanceKey: instanceKey,
			TurnID:      routerEventTurnID(ref, kind, instanceKey),
			PayloadJSON: string(raw),
			CreatedAt:   now,
		})
		if err != nil {
			return produced, err
		}
		if inserted {
			produced = append(produced, event)
			if probeGated {
				if err := routerStore.recordRouterProbe(ctx, probe, now); err != nil {
					return produced, err
				}
			}
		}
	}
	return produced, nil
}

// routerEventHealthInstanceKey 是巡检事件的实例键：同一现场（任务或回复）在同一
// 5 分钟桶里只报一条。
func routerEventHealthInstanceKey(kind RouterEventKind, ref string, at time.Time) string {
	return string(kind) + ":" + strings.TrimSpace(ref) + ":" + strconv.FormatInt(at.UTC().Unix()/int64(taskHealthBucket/time.Second), 10)
}

// routerEventHeartbeatInstanceKey uses the activity/run and its anchor directly.
// Reports and prior heartbeat events therefore advance the anchor, while repeats
// of the same event remain idempotent even when the sweep runs again immediately.
func routerEventHeartbeatInstanceKey(kind RouterEventKind, ref string, anchor time.Time) string {
	return string(kind) + ":" + strings.TrimSpace(ref) + ":" + strconv.FormatInt(anchor.UTC().Unix(), 10)
}

// listTaskHealthCandidates 只读「可能在跑」的任务：running 与 pending，
// 未归档。终态任务不需要巡检。
func listTaskHealthCandidates(ctx context.Context, store *TaskStore, rootID string) ([]taskHealthTask, error) {
	rows, err := store.db.QueryContext(ctx, `
SELECT id, status, main_session_key FROM tasks
WHERE root_id = ? AND archived_at = '' AND status IN (?, ?)
ORDER BY updated_at ASC LIMIT ?`,
		rootID, StatusRunning, StatusPending, taskHealthSweepLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []taskHealthTask
	for rows.Next() {
		var task taskHealthTask
		if err := rows.Scan(&task.ID, &task.Status, &task.MainSessionKey); err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, rows.Err()
}

// taskHealthInputFor 取一个任务的判定事实：在飞回复、open 节点、会话活性、水位。
func (s *Service) taskHealthInputFor(ctx context.Context, store *TaskStore, rootID string, task taskHealthTask, now time.Time) (taskHealthInput, error) {
	replies, err := runningTurnReplies(ctx, store, task.ID)
	if err != nil {
		return taskHealthInput{}, err
	}
	openNodes, err := taskHasOpenNodes(ctx, store, task.ID)
	if err != nil {
		return taskHealthInput{}, err
	}
	// 判活必须覆盖全部绑定会话：显式发起的 Run 把共享会话写在
	// runflows.session_key，节点会话写在 runflow_nodes.session_key，
	// 它们都不会出现在 tasks.main_session_key 里。只看主会话会把一个正在干活的
	// Run 每 5 分钟判一次孤儿（#112 连续 17 条 task_orphaned）。
	live := s.taskRuntimeLive(ctx, store, task.ID, "")
	for i := range replies {
		if watermark, known := s.SessionTurnWatermark(rootID, replies[i].SessionKey); known {
			replies[i].LastOutput, replies[i].OutputKnown = watermark, true
		}
	}
	var lastReportRaw string
	if err := store.db.QueryRowContext(ctx, `
SELECT COALESCE(MAX(created_at), '') FROM task_activities
WHERE task_id = ? AND author = 'router' AND hidden = 0`, task.ID).Scan(&lastReportRaw); err != nil {
		return taskHealthInput{}, err
	}
	var lastHeartbeatRaw, lastHeartbeatPayload string
	err = store.db.QueryRowContext(ctx, `
SELECT created_at, COALESCE(payload_json, '') FROM router_events
WHERE task_id = ? AND kind = ?
ORDER BY created_at DESC, rowid DESC LIMIT 1`,
		task.ID, string(RouterEventTurnHeartbeat)).Scan(&lastHeartbeatRaw, &lastHeartbeatPayload)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return taskHealthInput{}, err
	}
	heartbeat, err := taskHeartbeat(ctx, store, task.ID, replies)
	if err != nil {
		return taskHealthInput{}, err
	}
	return taskHealthInput{
		Status: task.Status, Now: now, Replies: replies, OpenNodes: openNodes, SessionLive: live,
		Heartbeat: heartbeat, LastReportAt: parseActivityTime(lastReportRaw),
		LastHeartbeatAt:       parseRouterTime(lastHeartbeatRaw),
		LastHeartbeatEvidence: routerHeartbeatEvidenceFingerprint(lastHeartbeatPayload),
	}, nil
}

func taskHeartbeat(ctx context.Context, store *TaskStore, taskID string, replies []taskHealthReply) (*taskHealthHeartbeat, error) {
	if len(replies) > 0 {
		reply := replies[0]
		return &taskHealthHeartbeat{ActivityID: reply.ActivityID, SessionKey: reply.SessionKey, StartedAt: reply.CreatedAt}, nil
	}
	var heartbeat taskHealthHeartbeat
	var startedRaw string
	err := store.db.QueryRowContext(ctx, `
SELECT r.id, COALESCE(r.session_key, ''), r.updated_at
FROM runflow_nodes n
JOIN runflows r ON r.id = n.run_id
WHERE r.task_id = ? AND n.status = ?
ORDER BY r.updated_at DESC
LIMIT 1`, taskID, RunflowNodeRunning).Scan(&heartbeat.RunID, &heartbeat.SessionKey, &startedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	heartbeat.StartedAt = parseRouterTime(startedRaw)
	return &heartbeat, nil
}

// runningTurnReplies 读任务仍在 pending/running 的回复行。
func runningTurnReplies(ctx context.Context, store *TaskStore, taskID string) ([]taskHealthReply, error) {
	rows, err := store.db.QueryContext(ctx, `
SELECT id, session_key, created_at FROM task_activities
WHERE task_id = ? AND type = ? AND status IN (?, ?)
ORDER BY created_at ASC`,
		taskID, ActivityTypeAgentReply, ActivityStatusPending, ActivityStatusRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []taskHealthReply
	for rows.Next() {
		var reply taskHealthReply
		var created string
		if err := rows.Scan(&reply.ActivityID, &reply.SessionKey, &created); err != nil {
			return nil, err
		}
		reply.CreatedAt = parseActivityTime(created)
		out = append(out, reply)
	}
	return out, rows.Err()
}

// taskHasOpenNodes 报告任务是否还有未终态的节点（引擎随时可能继续推进）。
func taskHasOpenNodes(ctx context.Context, store *TaskStore, taskID string) (bool, error) {
	var one int
	err := store.db.QueryRowContext(ctx, `
SELECT 1 FROM runflow_nodes n
JOIN runflows r ON r.id = n.run_id
WHERE r.task_id = ? AND n.status IN (?, ?)
LIMIT 1`,
		taskID, RunflowNodePending, RunflowNodeRunning).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// stalestReply 取水位最旧的那条回复行（调用前已确保至少一条可用）。
func stalestReply(replies []taskHealthReply, now time.Time) taskHealthReply {
	var best taskHealthReply
	bestIdle := time.Duration(-1)
	for _, reply := range replies {
		if !reply.OutputKnown {
			continue
		}
		idle := now.Sub(reply.LastOutput)
		if idle > bestIdle {
			best, bestIdle = reply, idle
		}
	}
	return best
}

// routerEventHealthKind 报告该事件是否属于巡检/恢复事件（没有 Run）。
func routerEventHealthKind(kind RouterEventKind) bool {
	switch kind {
	case RouterEventTurnStalled, RouterEventTaskOrphaned, RouterEventTurnHeartbeat, RouterEventTurnInterrupted:
		return true
	default:
		return false
	}
}

// routerEventHealthUnverified 把载荷里的现场事实写成模型能直读的句子。这些话是
// 证据，不是面向用户的成品文案 —— Router 要照它们决定「重试还是告知」。
func routerEventHealthUnverified(event RouterEvent) []string {
	var payload map[string]any
	_ = json.Unmarshal([]byte(strings.TrimSpace(event.PayloadJSON)), &payload)
	switch event.Kind {
	case RouterEventTurnStalled:
		idleMS, _ := payload["stalled_for_ms"].(float64)
		// 只陈述观察到的事实：输出水位空闲 ≠ 执行停止。长工具调用（编译、
		// 整包测试）期间完全没有 stream frame 是正常现场，不能让 Router 把
		// 它当成卡死证据去取消/重试。
		line := "output watermark idle: no new stream output for " +
			(time.Duration(idleMS) * time.Millisecond).Round(time.Second).String() +
			" while the turn is still marked running; this is not evidence that execution stopped"
		if replying, _ := payload["replying"].(bool); replying {
			line += "; the session probe still reports it as replying, so the output watermark is the only evidence here"
		}
		return []string{line}
	case RouterEventTurnInterrupted:
		return []string{"interrupted turn: the process ended while this turn was still running; the reply was settled as cancelled and the transcript may be incomplete"}
	case RouterEventTaskOrphaned:
		return []string{"orphaned task: the task is marked running, but no session is live, no node is open and no reply is in flight"}
	case RouterEventTurnHeartbeat:
		since, _ := payload["since"].(string)
		return []string{"heartbeat event: turn still running since " + since + "; progress is unverified until the transcript is read"}
	default:
		return nil
	}
}
