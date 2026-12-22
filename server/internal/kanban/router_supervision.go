package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// Router 主动监管（Plan 2026-11-20 B8/B9）。S0 只做观测：把「派出去的 worker 现在
// 怎么样」整理成结构化事实挂到 run_failed / run_stalled 事件上，不调模型、不改
// 任何权威状态。S1（shadow）与 S2（有限执行）在同一份观测上叠加动作。

// RouterSupervisionMode 是监管开关。off 不采集；shadow 采集并让 Router 给方案但
// 不执行；on 允许有限执行（S2）。
type RouterSupervisionMode string

const (
	RouterSupervisionOff    RouterSupervisionMode = "off"
	RouterSupervisionShadow RouterSupervisionMode = "shadow"
	RouterSupervisionOn     RouterSupervisionMode = "on"
)

const (
	// defaultSupervisionMaxRetriesPerNode 是每节点最多几次监管重试（用户裁定 B8-1）。
	defaultSupervisionMaxRetriesPerNode = 2
	// defaultSupervisionMaxActionsPerRun 是每 Run 最多几个监管动作（用户裁定 W1 T2：
	// 12 个）。只算有副作用的动作（重试 / 唤醒 / 重开 / 通知 / 升级 / 取消），
	// say / ask_user / silent 不计。
	defaultSupervisionMaxActionsPerRun = 12
	// defaultSupervisionMaxActionsPerHour 是同一任务最近一小时最多几个监管动作
	// （用户裁定 W1 T2：20 个）。与 Run 额度独立判，任一用尽即停。
	defaultSupervisionMaxActionsPerHour = 20
	// supervisionNodeLimit 限制观测里每类节点的条数，保证 payload 有界（事件总上限 8 KiB）。
	supervisionNodeLimit = 8
	// supervisionSummaryLimit 限制失败摘要长度，避免把整段错误正文塞进事件。
	supervisionSummaryLimit = 240
	// defaultSupervisionQuotaHold 是拿不到上游重置时刻时的挂起时长。
	defaultSupervisionQuotaHold = 15 * time.Minute
	// supervisionQuotaHoldMin/Max 夹住挂起时长：太短等于原地重试，太长则整轮停摆。
	supervisionQuotaHoldMin = time.Minute
	supervisionQuotaHoldMax = 6 * time.Hour
)

// RouterSupervisionConfig 挂在 RouterConfig 上，来自 config.json 的
// router.supervision 段（S0 只做观测与预算事实）。
type RouterSupervisionConfig struct {
	Mode              RouterSupervisionMode
	MaxRetriesPerNode int
	// MaxActionsPerRun 是每 Run 的监管动作额度；MaxActionsPerHour 是同一任务滚动
	// 一小时的额度。两者独立判，任一用尽就停手交给用户。
	MaxActionsPerRun  int
	MaxActionsPerHour int
	// QuotaHold 是撞到用量上限时挂起多久（拿不到上游重置时刻时用它）。
	QuotaHold time.Duration
}

// Normalized 收敛未知模式与非法预算；零值保持「不采集」。
func (c RouterSupervisionConfig) Normalized() RouterSupervisionConfig {
	switch RouterSupervisionMode(strings.ToLower(strings.TrimSpace(string(c.Mode)))) {
	case RouterSupervisionShadow:
		c.Mode = RouterSupervisionShadow
	case RouterSupervisionOn:
		c.Mode = RouterSupervisionOn
	default:
		c.Mode = RouterSupervisionOff
	}
	if c.MaxRetriesPerNode <= 0 {
		c.MaxRetriesPerNode = defaultSupervisionMaxRetriesPerNode
	}
	if c.MaxActionsPerRun <= 0 {
		c.MaxActionsPerRun = defaultSupervisionMaxActionsPerRun
	}
	if c.MaxActionsPerHour <= 0 {
		c.MaxActionsPerHour = defaultSupervisionMaxActionsPerHour
	}
	if c.QuotaHold <= 0 {
		c.QuotaHold = defaultSupervisionQuotaHold
	}
	if c.QuotaHold < supervisionQuotaHoldMin {
		c.QuotaHold = supervisionQuotaHoldMin
	}
	if c.QuotaHold > supervisionQuotaHoldMax {
		c.QuotaHold = supervisionQuotaHoldMax
	}
	return c
}

// SupervisionFailureKind 决定 S2 能对失败节点做什么：只有 retryable 允许自动重试；
// uncertain（例如 worktree 合并状态不明）一律只通知，绝不自动重试。
type SupervisionFailureKind string

const (
	SupervisionFailureRetryable    SupervisionFailureKind = "retryable"
	SupervisionFailureNonRetryable SupervisionFailureKind = "non_retryable"
	SupervisionFailureUncertain    SupervisionFailureKind = "uncertain"
	// SupervisionFailureQuota 是撞到上游用量/速率上限：不是节点的错，也不该在几秒内
	// 连续重试，改为挂到重置时刻再跑。
	SupervisionFailureQuota SupervisionFailureKind = "quota"
	// SupervisionFailureEvidenceFailed 只出现在 completion_blocked 事件回合：
	// 节点本身跑完了，但完成契约在它身上不成立，补做上限由契约的 MaxRepairs
	// 独立把关（不受每节点重试预算约束）。
	SupervisionFailureEvidenceFailed SupervisionFailureKind = "evidence_failed"
)

// NodeProgressView 是节点会话的三档进度摘要：最近文本 + 最近工具调用 +
// 在途工具。文本只放尾部截断，不含 thinking；工具调用只放标题/状态/路径。
type NodeProgressView struct {
	LatestText   string   `json:"latest_text,omitempty"`
	Calls        []string `json:"calls,omitempty"`
	InFlightTool string   `json:"in_flight_tool,omitempty"`
}

// SupervisionNodeState 是单个节点在观测时刻的水位。
type SupervisionNodeState struct {
	NodeID        string `json:"node_id"`
	RunflowNodeID string `json:"node_run_id"`
	NodeKind      string `json:"node_kind,omitempty"`
	Status        string `json:"status"`
	// PendingReason 只是诊断：节点停在等待上时在等什么，不是状态机的第二层。
	PendingReason string                 `json:"pending_reason,omitempty"`
	IdleSeconds   int                    `json:"idle_seconds,omitempty"`
	RetriesUsed   int                    `json:"retries_used,omitempty"`
	StartedAt     string                 `json:"started_at,omitempty"`
	Replying      bool                   `json:"replying,omitempty"`
	FailureKind   SupervisionFailureKind `json:"failure_kind,omitempty"`
	Summary       string                 `json:"summary,omitempty"`
	// Progress 只在观测时成功读到该节点会话转录后非空（见 attachNodeProgress）。
	Progress *NodeProgressView `json:"progress,omitempty"`
}

// SupervisionObservation 是事件 payload 里的 supervision 块。它只含计数与节点水位，
// 刻意不带会话键/转录：事件 payload 的既有约束是「不泄漏 session」。
type SupervisionObservation struct {
	resumeTargets map[string]string

	CompletedNodes []SupervisionNodeState `json:"-"`
	Mode           RouterSupervisionMode  `json:"mode"`
	RunID          string                 `json:"run_id"`
	TaskID         string                 `json:"task_id"`
	TaskStatus     string                 `json:"task_status,omitempty"`
	OpenNodes      []SupervisionNodeState `json:"open_nodes,omitempty"`
	FailedNodes    []SupervisionNodeState `json:"failed_nodes,omitempty"`
	// UnknownNodes 单独成类：状态不明（unknown）的尝试不进 FailedNodes。
	// Router 看到它只能先读会话确认实际进度，不能直接当失败重试——#78
	// 一轮里 Router 把 unknown 当失败开新会话，worker 反复重查远端进程。
	UnknownNodes   []SupervisionNodeState `json:"unknown_nodes,omitempty"`
	CancelledNodes []SupervisionNodeState `json:"cancelled_nodes,omitempty"`
	// UnverifiedNodes 是「节点已收尾，但结论是结果转换器兜底出来的」：机器没核对过
	// 实际产出，完成契约在这一项上不成立（见 evaluateNodeDone 的 unverified 分支）。
	// 它单独成类而不是并进 FailedNodes —— 节点是成功的，缺的是核对。Router 的出路
	// 是读会话判清后用 router_reconcile_node 定论；此前这一档只标「等用户确认」，
	// 而确认没有生产入口，任务只能一轮轮 park（2026-12-17 砍掉那一档）。
	UnverifiedNodes   []SupervisionNodeState `json:"unverified_nodes,omitempty"`
	LastProgressAt    string                 `json:"last_progress_at,omitempty"`
	MaxRetriesPerNode int                    `json:"max_retries_per_node"`
	RetriesLeft       int                    `json:"retries_left"`
	ActionsLastHour   int                    `json:"actions_last_hour"`
	ActionBudget      int                    `json:"action_budget"`
	// ActionsThisRun / RunActionBudget 是每 Run 的额度水位（W1 T2）；ActionsLastHour /
	// ActionBudget 是同一任务滚动一小时的额度。两个窗口独立判。
	ActionsThisRun  int `json:"actions_this_run"`
	RunActionBudget int `json:"run_action_budget"`
	// Direct 只在直连回合的监管块里出现（那条事件没有 Run，节点段不适用）。
	Direct *SupervisionDirectState `json:"direct,omitempty"`
	// EvidenceFailedNodes 只出现在 completion_blocked 事件回合：这些节点的缺口
	// 还值得补做，且补做对象是节点级重试。它不并进 FailedNodes，免得普通监管
	// 回合把「跑了但证据不成立」误当成「跑失败了」。
	EvidenceFailedNodes []SupervisionNodeState `json:"evidence_failed_nodes,omitempty"`
}

// supervisionObservation 汇总一个 Run 的 open/failed 节点水位。mode 不再是总闸：
// off 也照常返回事实（Mode 如实报 off），控制动作是否执行由动作校验与
// supervisionActionSplit 的 shadow 干跑决定。它只读库，不调模型、不写任何状态。
func (s *Service) supervisionObservation(ctx context.Context, store *TaskStore, task Task, run *Runflow, now time.Time) *SupervisionObservation {
	if s == nil || store == nil || run == nil {
		return nil
	}
	// 服务未显式注入配置时 routerConfig 是零值，这里就地归一化，避免把「未配置」
	// 读成一个空模式（空模式也要按 off 处理）。
	cfg := s.RouterConfig().Supervision.Normalized()
	runflowNodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return nil
	}
	obs := &SupervisionObservation{
		Mode:              cfg.Mode,
		RunID:             run.ID,
		TaskID:            run.TaskID,
		TaskStatus:        task.Status,
		MaxRetriesPerNode: cfg.MaxRetriesPerNode,
		ActionBudget:      cfg.MaxActionsPerHour,
		RunActionBudget:   cfg.MaxActionsPerRun,
	}
	// 唯一 Node 模型：每个节点至多一行（Loop 行就地轮换迭代），水位只认那一行；
	// 重试次数读节点行上的确定性计数 supervision_retries（见 supervisionRetriesUsed）。
	latest := map[string]RunflowNode{}
	for _, nr := range runflowNodes {
		if _, ok := latest[nr.NodeID]; ok {
			continue
		}
		latest[nr.NodeID] = nr
	}
	var lastProgress time.Time
	noteProgress := func(at time.Time) {
		if at.After(lastProgress) {
			lastProgress = at
		}
	}
	for _, nr := range runflowNodes {
		if !nr.FinishedAt.IsZero() {
			noteProgress(nr.FinishedAt)
		} else if !nr.StartedAt.IsZero() {
			noteProgress(nr.StartedAt)
		}
	}
	obs.resumeTargets = map[string]string{}
	for _, node := range run.Graph.Nodes {
		if node.Kind != NodeKindAgent {
			continue
		}
		row, exists := latest[node.ID]
		// recovery-pending 不是 resume 目标：它等的是重试收口，不是唤醒。
		if exists && row.LoopPath == "" && (row.Status == RunflowNodeSkipped ||
			row.Status == RunflowNodePending && row.PendingReason != RunflowNodePendingReasonRecoveryRequired) {
			obs.resumeTargets[node.ID] = row.ID
		}
		if !exists && (run.NodeStates[node.ID] == "" || run.NodeStates[node.ID] == RunflowNodePending) {
			obs.resumeTargets[node.ID] = ""
		}
	}
	usedMax := 0
	for _, nr := range latest {
		node, _ := workflowNodeByID(run.Graph, nr.NodeID)
		state := SupervisionNodeState{
			NodeID:        nr.NodeID,
			RunflowNodeID: nr.ID,
			NodeKind:      node.Kind,
			Status:        nr.Status,
			PendingReason: nr.PendingReason,
		}
		if used := supervisionRetriesUsed(runflowNodes, nr.NodeID); used > 0 {
			state.RetriesUsed = used
		}
		switch {
		case nr.Status == RunflowNodePending && nr.PendingReason == RunflowNodePendingReasonRecoveryRequired:
			// 待核实的 pending 是旧 unknown 的承载：临时态，不是结论。
			state.FailureKind, state.Summary = classifySupervisionFailure(nr)
			if state.RetriesUsed > usedMax {
				usedMax = state.RetriesUsed
			}
			if len(obs.UnknownNodes) < supervisionNodeLimit {
				obs.UnknownNodes = append(obs.UnknownNodes, state)
			}
		case nr.Status == RunflowNodeRunning || nr.Status == RunflowNodePending:
			if !nr.StartedAt.IsZero() {
				state.StartedAt = nr.StartedAt.UTC().Format(routerTimeLayout)
				if idle := int(now.Sub(nr.StartedAt).Seconds()); idle > 0 {
					state.IdleSeconds = idle
				}
			}
			if nr.Status == RunflowNodeRunning {
				state.Replying = s.sessionRunning(nr.SessionKey)
			}
			if len(obs.OpenNodes) < supervisionNodeLimit {
				obs.OpenNodes = append(obs.OpenNodes, state)
			}
		case nr.Status == RunflowNodeSuccess, nr.Status == RunflowNodeSkipped:
			if nr.Status == RunflowNodeSuccess && node.Kind == NodeKindAgent && nr.LoopPath == "" {
				obs.CompletedNodes = append(obs.CompletedNodes, state)
			}
			if unverified, _ := nr.Output["unverified"].(bool); unverified {
				state.Summary = "结论是转换器兜底的 done，没有核对过实际产出"
				if len(obs.UnverifiedNodes) < supervisionNodeLimit {
					obs.UnverifiedNodes = append(obs.UnverifiedNodes, state)
				}
			}
		case nr.Status == RunflowNodeFail, nr.Status == RunflowNodeCancelled:
			state.FailureKind, state.Summary = classifySupervisionFailure(nr)
			if state.RetriesUsed > usedMax {
				usedMax = state.RetriesUsed
			}
			if nr.Status == RunflowNodeCancelled {
				if len(obs.CancelledNodes) < supervisionNodeLimit {
					obs.CancelledNodes = append(obs.CancelledNodes, state)
				}
			} else {
				if len(obs.FailedNodes) < supervisionNodeLimit {
					obs.FailedNodes = append(obs.FailedNodes, state)
				}
			}
		}
	}
	if !lastProgress.IsZero() {
		obs.LastProgressAt = lastProgress.UTC().Format(routerTimeLayout)
	}
	obs.RetriesLeft = cfg.MaxRetriesPerNode - usedMax
	if obs.RetriesLeft < 0 {
		obs.RetriesLeft = 0
	}
	obs.ActionsThisRun, obs.ActionsLastHour = s.supervisionActionUsage(ctx, store, run.TaskID, run.ID, now)
	return obs
}

// supervisionActionUsage 数监管动作的真实用量：本 Run 一个数、同任务滚动一小时一个数。
// 口径是「有副作用的动作」而不是「决策回合」—— 一个回合里两个动作算两个（W1 T2）。
// 只数已应用与正在应用的决策（applied / applying）：被校验拒绝的回合没产生副作用。
// 读不到就全记 0，不影响事件本身。
func (s *Service) supervisionActionUsage(ctx context.Context, store *TaskStore, taskID, runID string, now time.Time) (thisRun, lastHour int) {
	if store == nil || strings.TrimSpace(taskID) == "" {
		return 0, 0
	}
	cutoff := now.UTC().Add(-time.Hour).Format(routerTimeLayout)
	rows, err := store.db.QueryContext(ctx,
		`SELECT actions_json, trigger_ref, created_at FROM router_decisions
		 WHERE task_id=? AND status IN (?,?) AND (created_at>=? OR trigger_ref=? OR trigger_ref LIKE ?)`,
		taskID, string(RouterDecisionApplied), string(RouterDecisionApplying), cutoff,
		runID, runID+":a%")
	if err != nil {
		return 0, 0
	}
	defer rows.Close()
	for rows.Next() {
		var raw, triggerRef, createdAt string
		if err := rows.Scan(&raw, &triggerRef, &createdAt); err != nil {
			continue
		}
		var actions []RouterAction
		if err := json.Unmarshal([]byte(raw), &actions); err != nil {
			continue
		}
		count := supervisionSideEffectActionCount(actions)
		if count == 0 {
			continue
		}
		if strings.TrimSpace(runID) != "" && supervisionTriggerRefMatchesRun(triggerRef, runID) {
			thisRun += count
		}
		if createdAt >= cutoff {
			lastHour += count
		}
	}
	return thisRun, lastHour
}

// supervisionTriggerRefMatchesRun 认两种实例键：裸 runID（第一波失败/停摆）与
// `<runID>:a<N>`（同一 Run 的第 N 波，见 run_failed 唯一键的处理）。
func supervisionTriggerRefMatchesRun(ref, runID string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	return ref == runID || strings.HasPrefix(ref, runID+":a")
}

// supervisionSideEffectActionCount 数一个决策里真正消耗预算的动作。say / ask_user /
// silent 不是副作用，不计入。
func supervisionSideEffectActionCount(actions []RouterAction) int {
	n := 0
	for _, action := range actions {
		if supervisionIsWriteAction(action.Kind) {
			n++
		}
	}
	return n
}

// classifySupervisionFailure 给失败节点分级并附一段可读摘要。顺序：结构化证据
// （worktree_error、unknown 状态）优先，其次按错误文本，最后保守落到不可重试。
func classifySupervisionFailure(nr RunflowNode) (SupervisionFailureKind, string) {
	summary := supervisionFailureSummary(nr)
	if worktreeErr, _ := nr.Output["worktree_error"].(string); strings.TrimSpace(worktreeErr) != "" {
		return SupervisionFailureUncertain, "workspace merge state is unknown: " + summary
	}
	if nr.Status == RunflowNodePending && nr.PendingReason == RunflowNodePendingReasonRecoveryRequired {
		return SupervisionFailureUncertain, summary
	}
	if nr.Status == RunflowNodeCancelled {
		return SupervisionFailureNonRetryable, summary
	}
	return supervisionFailureKindForText(summary), summary
}

// supervisionFailureKindForText 只按错误文本分级。节点失败之外的瞬时失败
// （Router 自己的回合超时、模型流中断）也走这一套口径：能不能重试由文本决定，
// 而不是每个调用点各写一份关键字表。
func supervisionFailureKindForText(summary string) SupervisionFailureKind {
	text := strings.ToLower(summary)
	for _, mark := range []string{"invalid", "unauthorized", "forbidden", "permission denied",
		"validation", "merge conflict", "not found"} {
		if strings.Contains(text, mark) {
			return SupervisionFailureNonRetryable
		}
	}
	// 用量/速率上限先判：它们以前落在 retryable 里，结果是几百毫秒内再次 429、两次
	// 重试预算烧光。现在改判 quota，由挂起路径排到重置时刻。
	for _, mark := range []string{"rate limit", "rate_limit", "ratelimit", "usage limit",
		"quota", "too many requests", "overloaded", "429"} {
		if strings.Contains(text, mark) {
			return SupervisionFailureQuota
		}
	}
	for _, mark := range []string{"timeout", "timed out", "deadline exceeded", "stream ended",
		"unexpected eof", "connection reset", "broken pipe", "temporarily unavailable",
		"502", "503", "504"} {
		if strings.Contains(text, mark) {
			return SupervisionFailureRetryable
		}
	}
	return SupervisionFailureNonRetryable
}

// supervisionFailureSummary 从节点输出里取一段短摘要；优先 error，其次 message。
func supervisionFailureSummary(nr RunflowNode) string {
	for _, key := range []string{"error", "message", "reason", "worktree_error"} {
		value, _ := nr.Output[key].(string)
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if len(value) > supervisionSummaryLimit {
			value = value[:supervisionSummaryLimit] + "…"
		}
		return value
	}
	return "node ended " + nr.Status + " without a recorded reason"
}

// supervisionDecisionStats 统计监管用量：最近一小时的监管动作回合数，与最近
// 24 小时的监管决策数。只读，读不到就记 0（诊断快照不能因为统计失败而报错）。
func supervisionDecisionStats(ctx context.Context, db *sql.DB, now time.Time) (lastHour, recent int) {
	if db == nil {
		return 0, 0
	}
	now = now.UTC()
	hourCutoff := now.Add(-time.Hour).Format(routerTimeLayout)
	dayCutoff := now.Add(-24 * time.Hour).Format(routerTimeLayout)
	var hour, day sql.NullInt64
	err := db.QueryRowContext(ctx, `
SELECT SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END), COUNT(*)
FROM router_decisions
WHERE trigger_kind IN (?, ?, ?) AND created_at >= ?`,
		hourCutoff,
		string(RouterTriggerRunFailed), string(RouterTriggerRunStalled),
		string(RouterTriggerCompletionBlocked),
		dayCutoff).Scan(&hour, &day)
	if err != nil {
		return 0, 0
	}
	return int(hour.Int64), int(day.Int64)
}
