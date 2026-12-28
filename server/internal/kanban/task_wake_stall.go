package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Project Router 4b 停滞检测（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
// 只观察已有的持久事实与只读探针，不调用模型、不改变任务执行。
const (
	taskWakeStallFirstOutputAfter = 10 * time.Minute
	taskWakeStallNoProgressAfter  = 30 * time.Minute
	taskWakeStallEscalateAfter    = 30 * time.Minute
	taskWakeStallKindTurn         = "stalled_turn"
	taskWakeStallKindProgress     = "stalled_no_progress"
	taskWakeStallPhaseNotice      = "notice"
	taskWakeStallPhaseEscalated   = "escalated"
)

type taskWakeStallCandidate struct {
	attemptKey string
	started    time.Time
	session    string
	node       RunflowNode
	direct     bool
}

func taskWakeStallEventAt(stamp string) string {
	at := parseProjectWaitTime(stamp)
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func (store *TaskStore) taskWakeStallControlKey(ctx context.Context, taskID string) string {
	var key string
	_ = store.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT id FROM task_events WHERE task_id=?
AND type IN ('task_paused','resumed','task_failed','cancelled','completed','reopened') ORDER BY rowid DESC LIMIT 1),'')`, taskID).Scan(&key)
	return key
}

func taskWakeStallCandidateFor(ctx context.Context, store *TaskStore, taskID, runID, mainSession, startedRaw string, nodes []RunflowNode) (*taskWakeStallCandidate, error) {
	started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(startedRaw))
	if err != nil || started.IsZero() {
		return nil, nil
	}
	started = started.UTC()
	control := store.taskWakeStallControlKey(ctx, taskID)
	if runID == "" {
		if strings.TrimSpace(mainSession) == "" {
			return nil, nil
		}
		start := started.Format(time.RFC3339Nano)
		return &taskWakeStallCandidate{
			attemptKey: "direct:" + taskID + ":" + start + ":" + control,
			started:    started, session: mainSession, direct: true,
			node: RunflowNode{SessionKey: mainSession},
		}, nil
	}
	var chosen *RunflowNode
	for i := range nodes {
		n := &nodes[i]
		if n.Status != RunflowNodeRunning {
			continue
		}
		startedAt := n.StartedAt
		if startedAt.IsZero() {
			var stamp string
			_ = store.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT created_at FROM runflow_events
WHERE run_id=? AND type=? AND (node_run_id=? OR node_id=?) ORDER BY seq DESC LIMIT 1),'')`,
				runID, WorkflowEventNodeStarted, n.ID, n.NodeID).Scan(&stamp)
			if parsed, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(stamp)); parseErr == nil {
				startedAt = parsed.UTC()
			}
		}
		if startedAt.IsZero() {
			continue
		}
		copy := *n
		copy.StartedAt = startedAt
		if chosen == nil || startedAt.Before(chosen.StartedAt) || (startedAt.Equal(chosen.StartedAt) && copy.ID < chosen.ID) {
			chosen = &copy
		}
	}
	if chosen == nil {
		return nil, nil
	}
	start := chosen.StartedAt.UTC().Format(time.RFC3339Nano)
	key := fmt.Sprintf("node:%s:%d:%d:%s:%s", chosen.ID, chosen.ExecutionGen, chosen.BindingVersion, start, control)
	session := chosen.SessionKey
	if session == "" {
		session = mainSession
	}
	return &taskWakeStallCandidate{attemptKey: key, started: chosen.StartedAt.UTC(), session: session, node: *chosen}, nil
}

// taskWakeStallFact 返回该已启动尝试应发出的停滞通知。owned=false 表示本轮
// 没有已启动尝试，继续沿用旧的已知水位判定。
func (s *Service) taskWakeStallFact(ctx context.Context, store *TaskStore, r *taskWakeRow,
	startedRaw, mainSession string, nodes []RunflowNode, status string, now time.Time) (owned bool, version string, keepPending bool, err error) {
	if status != StatusRunning {
		return false, "", false, nil
	}
	cand, err := taskWakeStallCandidateFor(ctx, store, r.TaskID, r.RunID, mainSession, startedRaw, nodes)
	if err != nil || cand == nil {
		return false, "", false, err
	}
	rootID := store.root.ID
	if err := ensureTaskWakeStallSchema(store.db); err != nil {
		return true, "", false, err
	}
	start := cand.started
	obs, err := store.taskWakeStallObserve(ctx, rootID, r.TaskID, r.RunID, cand.session, start)
	if err != nil {
		return true, "", false, err
	}
	if obs.Disconnected {
		return true, "", true, nil
	}
	var nodeOutput time.Time
	if r.RunID != "" && cand.node.ID != "" {
		nodeOutput, err = store.taskWakeStallNodeOutput(ctx, cand.node.ID)
		if err != nil {
			return true, "", false, err
		}
	}
	probe, probeOK := s.sessionLiveState(cand.session)
	watermark, wmKnown := s.SessionTurnWatermark(rootID, cand.session)
	if cand.session == "" {
		wmKnown = false
	}
	var calls []RouterToolCallBlock
	if cand.session != "" {
		if reader := s.routerToolCallReplayReader(); reader != nil {
			if got, readErr := reader.ReadCompletedToolCalls(ctx, rootID, cand.session); readErr == nil {
				calls = got
			}
		}
	}
	toolProgressAt, runningTool, err := store.taskWakeStallTools(ctx, rootID, r.TaskID, cand.attemptKey, calls, start, now)
	if err != nil {
		return true, "", false, err
	}
	progressAt := start
	if toolProgressAt.After(progressAt) {
		progressAt = toolProgressAt
	}
	outputSeen := false
	if nodeOutput.After(start) {
		outputSeen = true
	}
	if wmKnown && !watermark.Before(start) {
		outputSeen = true
	}
	if probeOK && probe.Active && probe.LastEventAt.After(start) {
		outputSeen = true
	}
	if obs.CheckpointAt.After(start) {
		outputSeen = true
		if obs.CheckpointAt.After(progressAt) {
			progressAt = obs.CheckpointAt
		}
	}
	if deliveryAt, deliveryErr := store.taskWakeStallDeliveryAt(ctx, rootID, r.TaskID, start); deliveryErr == nil {
		if deliveryAt.After(progressAt) {
			progressAt = deliveryAt
		}
	}
	if r.RunID != "" {
		events, eventErr := store.ListRunflowEvents(ctx, r.RunID)
		if eventErr != nil {
			return true, "", false, eventErr
		}
		for _, ev := range events {
			if ev.CreatedAt.After(start) && taskWakeStallEventRelevant(ev, cand.node) && ev.CreatedAt.After(progressAt) {
				progressAt = ev.CreatedAt
			}
		}
	}
	// 活探针：仅当前活回合明确仍在运行的长工具可豁免；结束/换绑/重启失联由适配器失败
	// 关闭。不实现端口的 reader（旧测试假注入路径）回退到 runningTool，行为不变。
	liveRunning := s.taskWakeLiveRunning(ctx, rootID, cand.session, now)
	exempt := obs.PIDComputation || runningTool || liveRunning
	if !exempt {
		exempt, err = store.taskWakeStallExempt(ctx, rootID, r.TaskID, r.RunID, cand.node)
		if err != nil {
			return true, "", false, err
		}
	}
	if exempt {
		return true, "", true, nil
	}
	probeInactive := probeOK && !probe.Active
	// A newly completed edit is output even when no text has streamed.
	// Replayed history sets only the baseline at start.
	confirmedNoOutput := !outputSeen && !toolProgressAt.After(start) && !probeInactive && (wmKnown || (probeOK && probe.Active))
	var kind, episode string
	var anchor time.Time
	// 已开始输出的任务仍要检测随后失联。只用本次尝试的输出水位，
	// 且进度证据新于水位时优先等待下一次可核实的输出。
	last := nodeOutput
	if wmKnown && watermark.After(last) {
		last = watermark
	}
	if probeOK && probe.Active && probe.LastEventAt.After(last) {
		last = probe.LastEventAt
	}
	if last.After(start) && !last.Before(progressAt) && now.Sub(last) >= taskHealthStallAfter {
		kind = taskWakeStallKindTurn
		anchor = last
		episode = cand.attemptKey + "|idle|" + formatProjectWaitTime(last)
	} else if confirmedNoOutput && now.Sub(start) >= taskWakeStallFirstOutputAfter {
		kind = taskWakeStallKindTurn
		anchor = start
		episode = cand.attemptKey + "|first|" + formatProjectWaitTime(start)
	} else if !confirmedNoOutput && now.Sub(progressAt) >= taskWakeStallNoProgressAfter {
		kind = taskWakeStallKindProgress
		anchor = progressAt
		episode = cand.attemptKey + "|progress|" + formatProjectWaitTime(progressAt)
	} else {
		return true, "", false, nil
	}
	d := taskWakeStallDetection{
		RootID: rootID, TaskID: r.TaskID, RunID: r.RunID,
		AttemptKey: cand.attemptKey, Kind: kind, Episode: episode,
		Anchor: formatProjectWaitTime(anchor), StartAt: start, Now: now,
	}
	if err := store.taskWakeStallClearPending(ctx, rootID, r.TaskID, &d, now); err != nil {
		return true, "", false, err
	}
	noticeVersion := taskWakeStallVersion(rootID, r.TaskID, r.RunID, cand.attemptKey, kind, episode, taskWakeStallPhaseNotice)
	notice, err := store.taskWakeStallUpsertPhase(ctx, d, kind, taskWakeStallPhaseNotice, noticeVersion)
	if err != nil {
		return true, "", false, err
	}
	if notice.DeliveredAt == "" {
		taskWakeStallSetEvent(r, kind, taskWakeStallPhaseNotice, cand.attemptKey, notice.FirstSeen, notice.Version)
		return true, notice.Version, true, nil
	}
	activeHandling, latestHandling, err := store.taskWakeStallHandling(ctx, rootID, r.TaskID, r.RunID, cand.session, parseProjectWaitTime(notice.DeliveredAt))
	if err != nil {
		return true, "", false, err
	}
	lastHandling := parseProjectWaitTime(notice.LastHandlingAt)
	if latestHandling.After(lastHandling) {
		if err := store.taskWakeStallRecordHandling(ctx, d, taskWakeStallPhaseNotice, latestHandling); err != nil {
			return true, "", false, err
		}
		lastHandling = latestHandling
	}
	if activeHandling {
		return true, "", true, nil
	}
	ref := parseProjectWaitTime(notice.DeliveredAt)
	if lastHandling.After(ref) {
		ref = lastHandling
	}
	if now.Sub(ref) < taskWakeStallEscalateAfter {
		return true, "", true, nil
	}
	escalateVersion := taskWakeStallVersion(rootID, r.TaskID, r.RunID, cand.attemptKey, kind, episode, taskWakeStallPhaseEscalated)
	escalated, err := store.taskWakeStallUpsertPhase(ctx, d, kind, taskWakeStallPhaseEscalated, escalateVersion)
	if err != nil {
		return true, "", false, err
	}
	if escalated.DeliveredAt != "" {
		return true, "", true, nil
	}
	taskWakeStallSetEvent(r, kind, taskWakeStallPhaseEscalated, cand.attemptKey, escalated.FirstSeen, escalated.Version)
	return true, escalated.Version, true, nil
}

func taskWakeStallSetEvent(r *taskWakeRow, reason, phase, attempt, firstSeen, version string) {
	r.Reason = reason
	r.Phase = phase
	r.Attempt = attempt
	r.At = taskWakeStallEventAt(firstSeen)
	r.Version = version
}

func taskWakeStallEventRelevant(ev RunflowEvent, node RunflowNode) bool {
	switch ev.Type {
	case WorkflowEventNodeSessionBound, WorkflowEventNodeAgentDone, WorkflowEventNodeWorktreeBound, WorkflowEventNodeSucceeded, WorkflowEventNodeFailed:
	default:
		return false
	}
	if ev.RunflowNodeID != "" {
		return node.ID == ev.RunflowNodeID
	}
	if node.NodeID != "" && ev.NodeID == node.NodeID {
		return true
	}
	return ev.NodeID == "" && ev.RunflowNodeID == ""
}

func (store *TaskStore) taskWakeStallClearAllPending(ctx context.Context, taskID string, now time.Time) error {
	if err := ensureTaskWakeStallSchema(store.db); err != nil {
		return err
	}
	return store.taskWakeStallClearPending(ctx, store.root.ID, taskID, nil, now)
}

func (store *TaskStore) taskWakeStallDeliver(ctx context.Context, tx *sql.Tx, event TaskWakeEvent, now time.Time) error {
	return store.taskWakeStallDelivered(ctx, tx, event, now)
}
