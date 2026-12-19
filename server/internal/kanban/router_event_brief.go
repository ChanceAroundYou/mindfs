package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// 运行期事件的证据 brief（Plan 2026-11-18，R1 T8）。
//
// coordinate 的事件回合不是「用户又说了什么」，而是「某个 Run 到了什么状态」。
// 所以事件 brief 必须描述**事件那个 Run** 的真实节点结果，而不是任务当前最新的
// Run；宁可显式写「未验证」，也不能让模型拿别的 Run 顶替，更不能把载荷/输出
// 无界放大进上下文。

const (
	routerEventBriefMaxNodes          = 20
	routerEventBriefOutputLimit       = 800 // 字节，UTF-8 截断后加 "…"
	routerEventBriefErrorLimit        = 500
	routerEventBriefPayloadBytes      = 2 * 1024
	routerEventBriefPayloadValueLimit = 500
	routerEventBriefUnverifiedLimit   = 10
)

// routerEventBriefUserMessageLimit 是运行期回合里原始留言正文的字节上限：比用户
// 活动摘录宽，避免事件回合把长需求砍成半句话；brief 超 24 KiB 时 capSituationBrief
// 会再收缩到 routerEventBriefUserMessageTrimLimit。
const routerEventBriefUserMessageLimit = 8000

// capSituationBrief 在事件 brief 上的补充裁剪阈值：节点先收缩到 10 条，未验证项
// 最后收缩到 5 条。两者都比正常上限更紧，因为它们排在活动与正文之前被砍。
const (
	routerEventBriefKeptNodes    = 10
	routerEventBriefKeptUnverifd = 5
)

// routerEventBriefPayloadKeys 是事件载荷唯一允许进入 brief 的白名单。未知键一律
// 丢弃并标 truncated：账本载荷可能带内部标识，brief 不是它的转储口。
var routerEventBriefPayloadKeys = []string{
	"run_id", "task_id", "node_id", "node_run_id", "gate_node_id",
	"status", "reason", "error", "attempt", "since", "activity_id",
	// 会话回合结算（turn_settled）：这一轮跑在哪个会话、跑了多久、有没有产出、
	// 是不是系统发起、有没有答复提问卡、是不是失败了（failed + error：失败
	// 回合也有「产出」——错误说明本身就是输出，只看 has_output 会把故障当正常
	// 结束）。excerpt 单独走 RouterBriefEvent.Excerpt（它有独立的长度上限，比
	// 普通载荷值宽松得多）。
	"session_key", "turn_id", "duration_ms", "has_output", "out_of_band", "answered_question", "failed",
	// 这一轮会话真实发生的工具调用次数：结算总结「有没有真实执行结果」的判据。
	"tool_calls",
	// 任务级巡检（turn_stalled / task_orphaned）与重启恢复（turn_interrupted）：
	// 现场事实 —— 停滞了多久、最后一次产出是什么时候、探针是否仍报在回复。
	"last_output_at", "stalled_for_ms", "replying", "open_nodes",
	// Worker 升级（worker_request）：哪个 Worker 会话、要做什么、目标与参数。
	// 缺了这些键，正常升级会被误标 truncated: true。
	"worker_session_key", "requested_action", "target", "params",
}

// routerEventBriefProducerKeys 是生产端自己写进事件载荷、但不进 brief 的键：
// `routerEventPayload` 的节点摘要（nodes / nodes_truncated / workflow_id /
// revision）、停摆事件的 started_at、启动对账的 open_node_runs / resumed /
// unknown。它们不是「未知键」——把自家摘要当成越界载荷，会让每条真实事件都报
// truncated，汇报里凭空多一句「载荷被截断、信息不全」。
var routerEventBriefProducerKeys = []string{
	"nodes", "nodes_truncated", "workflow_id", "revision",
	"started_at", "open_node_runs", "resumed", "unknown",
	// 主动监管的水位块由生产端写进载荷，事件回合原样挂回 brief.Supervision。
	"supervision",
	// 会话回合的产出摘要及其截断标记：由生产端写入、单独提升到
	// RouterBriefEvent.Excerpt / ExcerptTruncated，不当成越界载荷。
	"excerpt", "excerpt_truncated",
}

// routerEventBriefControlledKey 判断该键是否由生产端受控写入（白名单或摘要）。
func routerEventBriefControlledKey(key string) bool {
	for _, allowed := range routerEventBriefPayloadKeys {
		if key == allowed {
			return true
		}
	}
	for _, producer := range routerEventBriefProducerKeys {
		if key == producer {
			return true
		}
	}
	return false
}

type RouterBriefEvent struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	RunID      string         `json:"run_id"`
	TurnID     string         `json:"turn_id"`
	ChainDepth int            `json:"chain_depth"`
	Attempt    int            `json:"attempt,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
	Truncated  bool           `json:"truncated,omitempty"`
	// Excerpt 是会话回合（turn_settled）的产出摘录。它单独一个字段而不是塞
	// 进 Payload，是因为载荷值有统一的短上限，而这里的摘要要够 Router 判断这一轮
	// 的结果与决策。ExcerptTruncated=true 表示摘录末尾被截断，需用 router_read_node_session 读全文。
	Excerpt          string `json:"excerpt,omitempty"`
	ExcerptTruncated bool   `json:"excerpt_truncated,omitempty"`
}

type RouterBriefEvidence struct {
	TaskStatus   string                    `json:"task_status"`
	RunStatus    string                    `json:"run_status"`
	Nodes        []RouterBriefEvidenceNode `json:"nodes,omitempty"`
	OmittedNodes int                       `json:"omitted_nodes,omitempty"`
	Unverified   []string                  `json:"unverified,omitempty"`
	Truncated    bool                      `json:"truncated,omitempty"`
}

type RouterBriefEvidenceNode struct {
	NodeID         string `json:"node_id"`
	LoopPath       string `json:"loop_path,omitempty"`
	Iteration      int    `json:"iteration,omitempty"`
	Kind           string `json:"kind,omitempty"`
	Status         string `json:"status"`
	Attempt        int    `json:"attempt,omitempty"`
	OutputExcerpt  string `json:"output_excerpt,omitempty"`
	ErrorExcerpt   string `json:"error_excerpt,omitempty"`
	SessionPresent bool   `json:"session_present,omitempty"`
}

type RouterBriefBudget struct {
	MaxTurns       int `json:"max_turns"`
	TurnsUsed      int `json:"turns_used"` // 含本轮
	TurnsRemaining int `json:"turns_remaining"`
	ChainDepth     int `json:"chain_depth"`
	MaxChainDepth  int `json:"max_chain_depth"`
}

// attachRouterEventBrief 只在 turnBrief 拿到 trigger.Event 时调用：把事件本体、
// 事件 Run 的节点证据、未验证项与预算补进 brief，并清掉会串话的世界摘要。
func attachRouterEventBrief(ctx context.Context, store *TaskStore, brief *SituationBrief, event RouterEvent) error {
	if brief == nil {
		return errors.New("situation brief required")
	}
	if store == nil {
		return errors.New("task store unavailable")
	}
	payload, payloadTruncated := routerEventBriefPayload(event.PayloadJSON)
	brief.Event = &RouterBriefEvent{
		ID:               event.ID,
		Kind:             string(event.Kind),
		RunID:            event.RunID,
		TurnID:           event.TurnID,
		ChainDepth:       event.ChainDepth,
		Attempt:          event.Attempt,
		Payload:          payload,
		Truncated:        payloadTruncated,
		Excerpt:          routerEventBriefExcerpt(event.PayloadJSON),
		ExcerptTruncated: routerEventBriefExcerptTruncated(event.PayloadJSON),
	}
	brief.Trigger.Ref = event.ID
	attachRouterEventUserMessage(ctx, store, brief, event.UserActivityID)
	// 运行期动作本来就不允许开新执行；给出别的 Run 或 workflow 列表只会让模型
	// 把汇报写错对象。
	brief.LatestRun = nil
	brief.ActiveExecution = nil
	brief.Workflows = nil
	brief.Delivery = nil
	// 管理动作需要知道事件绑定的那一条 Run，而不是“任务最新 Run”。这里只挂事件
	// 自己的只读视图；会把别的 Run 串进来的 LatestRun/目录仍然保持为空。
	if runID := strings.TrimSpace(event.RunID); runID != "" {
		if run, err := store.WorkflowRunByID(ctx, runID); err == nil && run != nil && run.TaskID == brief.Task.ID {
			nodes, _ := store.ListWorkflowNodeRuns(ctx, run.ID)
			brief.EventRun = briefRun(ctx, store, run, Task{ID: brief.Task.ID}, nodes)
		}
	}

	taskStatus := brief.Task.Status
	if task, err := store.GetTask(ctx, brief.Task.ID); err == nil {
		taskStatus = task.Status
	}
	evidence := &RouterBriefEvidence{
		TaskStatus: taskStatus,
		RunStatus:  routerEventRunStatus(event.Kind),
	}
	brief.Evidence = evidence
	attachRouterEventEvidence(ctx, store, evidence, event)
	if brief.Event.Truncated {
		evidence.Unverified = append(evidence.Unverified,
			"event payload was truncated; only whitelisted fields are shown")
	}
	evidence.Unverified = capRouterEventUnverified(evidence.Unverified)

	used := 1
	if turns, countErr := countUserTurnDecisions(ctx, store.db, event.TaskID, event.UserActivityID); countErr != nil {
		return fmt.Errorf("count decisions: %w", countErr)
	} else {
		used += turns
	}
	remaining := RouterCoordinateMaxTurnsPerUserActivity - used
	if remaining < 0 {
		remaining = 0
	}
	brief.Budget = &RouterBriefBudget{
		MaxTurns:       RouterCoordinateMaxTurnsPerUserActivity,
		TurnsUsed:      used,
		TurnsRemaining: remaining,
		ChainDepth:     event.ChainDepth,
		MaxChainDepth:  routerEventMaxChainDepth,
	}
	return nil
}

// attachRouterEventUserMessage 用原始留言全文（上限 2000 字节）覆盖 build 阶段
// 写入的 500 字节摘要：事件回合要照着原始要求汇报。
func attachRouterEventUserMessage(ctx context.Context, store *TaskStore, brief *SituationBrief, userActivityID string) {
	userActivityID = strings.TrimSpace(userActivityID)
	if userActivityID == "" {
		return
	}
	act, err := NewActivityStore(store.db).Get(ctx, userActivityID)
	if err != nil || act == nil {
		return
	}
	brief.Trigger.UserMessage = &RouterBriefUserMessage{
		ID:             act.ID,
		Body:           truncateRouterText(act.Body, routerEventBriefUserMessageLimit),
		WorkflowChoice: act.WorkflowChoice,
		At:             act.CreatedAt.UTC().Format(rfc3339),
	}
}

func attachRouterEventNodes(ctx context.Context, store *TaskStore, evidence *RouterBriefEvidence, run *WorkflowRun, event RouterEvent) {
	runs, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		evidence.Unverified = append(evidence.Unverified, fmt.Sprintf("run %s: node runs unreadable: %v", run.ID, err))
		return
	}
	kinds := workflowNodeKinds(run)
	nodes := make([]RouterBriefEvidenceNode, 0, len(runs))
	for _, nodeRun := range runs {
		nodes = append(nodes, RouterBriefEvidenceNode{
			NodeID:         nodeRun.NodeID,
			LoopPath:       nodeRun.LoopPath,
			Iteration:      nodeRun.Iteration,
			Kind:           kinds[nodeRun.NodeID],
			Status:         nodeRun.Status,
			Attempt:        nodeRun.Attempt,
			OutputExcerpt:  truncateRouterText(nodeRunOutputSummary(nodeRun), routerEventBriefOutputLimit),
			ErrorExcerpt:   truncateRouterText(nodeRunErrorText(nodeRun), routerEventBriefErrorLimit),
			SessionPresent: strings.TrimSpace(nodeRun.SessionKey) != "",
		})
	}
	evidence.Unverified = append(evidence.Unverified, routerEventUnverifiedNodes(evidence.TaskStatus, event, nodes)...)
	if len(nodes) > routerEventBriefMaxNodes {
		keep := routerEventKeepNodeIndexes(nodes)
		trimmed := make([]RouterBriefEvidenceNode, 0, len(keep))
		for _, index := range keep {
			trimmed = append(trimmed, nodes[index])
		}
		evidence.OmittedNodes = len(nodes) - len(trimmed)
		evidence.Truncated = true
		nodes = trimmed
	}
	evidence.Nodes = nodes
}

// routerEventKeepNodeIndexes 选出保留的节点下标：按状态优先级取前 20 条（失败与
// 等待用户优先），同状态保持存储顺序，最后按下标还原存储顺序输出。
func routerEventKeepNodeIndexes(nodes []RouterBriefEvidenceNode) []int {
	indexes := make([]int, len(nodes))
	for i := range indexes {
		indexes[i] = i
	}
	sort.SliceStable(indexes, func(a, b int) bool {
		left, right := routerEventNodePriority(nodes[indexes[a]].Status), routerEventNodePriority(nodes[indexes[b]].Status)
		if left != right {
			return left < right
		}
		return indexes[a] < indexes[b]
	})
	indexes = indexes[:routerEventBriefMaxNodes]
	sort.Ints(indexes)
	return indexes
}

func routerEventNodePriority(status string) int {
	switch status {
	case NodeRunFail:
		return 0
	case NodeRunWaitingUser:
		return 1
	case NodeRunRunning:
		return 2
	case NodeRunQueued:
		return 3
	case NodeRunPending:
		return 4
	case NodeRunCancelled:
		return 5
	case NodeRunSuccess:
		return 6
	default:
		return 7
	}
}

// routerEventUnverifiedNodes 把「证据不足」写成模型能直读的事实。这些文案是
// 给模型看的证据，不是面向用户的成品文案。
func routerEventUnverifiedNodes(taskStatus string, event RouterEvent, nodes []RouterBriefEvidenceNode) []string {
	var out []string
	taskSettled := isTerminalStatus(taskStatus)
	hasWaitingUser, hasSuccess, runningNodeID := false, false, ""
	for _, node := range nodes {
		if taskSettled && !routerEventNodeSettled(node.Status) {
			out = append(out, fmt.Sprintf("node %s: %s while task is %s", node.NodeID, node.Status, taskStatus))
		}
		if node.Status == NodeRunSuccess {
			hasSuccess = true
			if node.OutputExcerpt == "" {
				out = append(out, fmt.Sprintf("node %s: success without recorded output", node.NodeID))
			}
		}
		if node.Status == NodeRunFail && node.ErrorExcerpt == "" {
			out = append(out, fmt.Sprintf("node %s: failed without recorded error", node.NodeID))
		}
		if node.Status == NodeRunWaitingUser {
			hasWaitingUser = true
		}
		if node.Status == NodeRunRunning && runningNodeID == "" {
			runningNodeID = node.NodeID
		}
	}
	if event.Kind == RouterEventRunStalled {
		nodeID := routerEventPayloadString(event.PayloadJSON, "node_id")
		if nodeID == "" {
			nodeID = runningNodeID
		}
		if nodeID != "" {
			out = append(out, fmt.Sprintf(
				"stalled event: node %s was still running at event time; not a verified failure", nodeID))
		}
	}
	if event.Kind == RouterEventGateWaiting && !hasWaitingUser {
		out = append(out, "gate_waiting event has no waiting_user node")
	}
	if event.Kind == RouterEventRunSettled && !hasSuccess {
		out = append(out, "completion event has no successful node")
	}
	return out
}

func routerEventNodeSettled(status string) bool {
	switch status {
	case NodeRunSuccess, NodeRunFail, NodeRunCancelled, NodeRunSkipped:
		return true
	default:
		return false
	}
}

// capRouterEventUnverified 把未验证项收敛到上限，并保留「还有 N 条」的可见性。
func capRouterEventUnverified(items []string) []string {
	if len(items) <= routerEventBriefUnverifiedLimit {
		return items
	}
	omitted := len(items) - routerEventBriefUnverifiedLimit
	out := make([]string, 0, routerEventBriefUnverifiedLimit+1)
	out = append(out, items[:routerEventBriefUnverifiedLimit]...)
	return append(out, fmt.Sprintf("… and %d more unverified items", omitted))
}

func routerEventRunStatus(kind RouterEventKind) string {
	switch kind {
	case RouterEventRunSettled:
		return "settled"
	case RouterEventRunFailed:
		return "failed"
	case RouterEventGateWaiting:
		return "gate_waiting"
	case RouterEventRunStalled:
		return "stalled"
	case RouterEventStartupReconcile:
		return "reconcile"
	case RouterEventTurnSettled:
		// 会话回合不属于任何 Run；用独立取值，避免上游把「没有 Run」读成失败。
		return "turn"
	case RouterEventTurnStalled:
		return "turn_stalled"
	case RouterEventTurnHeartbeat:
		return "turn_heartbeat"
	case RouterEventTurnInterrupted:
		return "turn_interrupted"
	case RouterEventWorkerRequest:
		// Worker 升级不属于任何 Run；独立取值，避免被读成缺失 Run。
		return "worker_request"
	case RouterEventTaskOrphaned:
		return "orphaned"
	default:
		return "unknown"
	}
}

// nodeRunErrorText 依次取节点 output 里的 error / reason 文本。
func nodeRunErrorText(nodeRun NodeRun) string {
	for _, key := range []string{"error", "reason"} {
		value, _ := nodeRun.Output[key].(string)
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func routerEventPayloadString(payloadJSON, key string) string {
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(payloadJSON)), &payload); err != nil {
		return ""
	}
	value, _ := payload[key].(string)
	return strings.TrimSpace(value)
}

// routerEventPayloadInt 读载荷里的整数字段（JSON 解出来是 float64）。读不到、
// 类型不对、负数一律按 0：这些是计数，缺省必须是「没有」而不是猜一个值。
func routerEventPayloadInt(payloadJSON, key string) int {
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(payloadJSON)), &payload); err != nil {
		return 0
	}
	switch value := payload[key].(type) {
	case float64:
		if value > 0 {
			return int(value)
		}
	case int:
		if value > 0 {
			return value
		}
	}
	return 0
}

// routerEventBriefPayload 只保留白名单键：字符串值截到 500 字节，累计超过 2KB
// 就停止追加，未知键与任何截断都置 truncated。载荷无法解析时按截断处理。
func routerEventBriefPayload(payloadJSON string) (map[string]any, bool) {
	payloadJSON = strings.TrimSpace(payloadJSON)
	if payloadJSON == "" {
		return nil, false
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(payloadJSON), &decoded); err != nil {
		return nil, true
	}
	truncated := false
	for key := range decoded {
		if !routerEventBriefControlledKey(key) {
			truncated = true
		}
	}
	payload := make(map[string]any, len(decoded))
	for _, key := range routerEventBriefPayloadKeys {
		value, ok := decoded[key]
		if !ok {
			continue
		}
		if text, isText := value.(string); isText {
			if len(text) > routerEventBriefPayloadValueLimit {
				truncated = true
			}
			value = truncateRouterText(text, routerEventBriefPayloadValueLimit)
		}
		candidate := make(map[string]any, len(payload)+1)
		for existingKey, existingValue := range payload {
			candidate[existingKey] = existingValue
		}
		candidate[key] = value
		raw, err := json.Marshal(candidate)
		if err != nil || len(raw) > routerEventBriefPayloadBytes {
			truncated = true
			break
		}
		payload = candidate
	}
	if len(payload) == 0 {
		payload = nil
	}
	return payload, truncated
}

// routerEventEffectID 是运行期汇报活动的确定标识：同一决策同一动作序号永远得到
// 同一活动 ID。空决策 ID 或负数序号返回空串，调用方保持随机 ID（不静默复用）。
func routerEventEffectID(decisionID string, seq int) string {
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" || seq < 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(decisionID + ":" + strconv.Itoa(seq)))
	return "act-rtev-" + hex.EncodeToString(sum[:])[:20]
}
