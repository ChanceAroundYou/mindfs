package kanban

import (
	"errors"
	"fmt"
	"strings"
)

// 主动监管的写入动作（S1 影子 / S2 有限执行）。它们只在带 supervision 块的
// 运行期事件回合可用：观测（S0）给出「哪些节点失败、失败属于哪一类、预算还剩
// 多少」，这里把观测变成动作。自由度改造后不再按「是否用户留言」设确认门槛：
// 失败分级只作观测事实，重试/唤醒由 Router 决定；每节点重试预算、按 Run / 按
// 小时的动作预算与取消类一致性保护继续生效。

const (
	supervisionRetryReason  = "supervisor_retry"
	supervisionResumeReason = "supervisor_resume"
)

// supervisionIsWriteAction 报这个动作是不是「监管写入」：影子模式只记录、on 才执行。
func supervisionIsWriteAction(kind RouterActionKind) bool {
	switch kind {
	case RouterActionRetryNode, RouterActionNotifyUser, RouterActionResumeRun, RouterActionEscalate,
		RouterActionRetryDirect, RouterActionCancelNode, RouterActionCancelRun, RouterActionCancelTask:
		return true
	default:
		return false
	}
}

// supervisionBudgetError 把「预算用尽」与其他校验失败分开：预算用尽不是模型
// 犯错，而是这台机器该停手了 —— 回合要停在 waiting_user 并把情况写给用户，
// 而不是把事件标成失败后悄悄收场。
type supervisionBudgetError struct{ reason string }

func (e *supervisionBudgetError) Error() string { return e.reason }

func isSupervisionBudgetError(err error) bool {
	var target *supervisionBudgetError
	return errors.As(err, &target)
}

// validateSupervisionActions 校验监管写入动作。影子模式同样要过这一关：影子
// 记录的是「本来会发生什么」，因此可重试性、预算与参数都必须与 on 一致。
func validateSupervisionActions(brief *SituationBrief, actions []RouterAction, config RouterConfig) error {
	cfg := config.Supervision.Normalized()
	var obs *SupervisionObservation
	if brief != nil {
		obs = brief.Supervision
	}
	for _, action := range actions {
		switch action.Kind {
		case RouterActionRetryNode:
			if obs == nil {
				return errors.New("retry_node requires a supervision block; this turn has none")
			}
			target, ok := supervisionFailedNode(obs, action)
			if !ok {
				return fmt.Errorf("retry_node targets an unknown failed node (node_run_id=%q): %s",
					action.NodeRunID, supervisionFailedNodeList(obs))
			}
			// unknown 只在读过会话后才许重试：状态不明意味着旧尝试可能还
			// 在远端跑着，不看转录直接开新尝试就是 #78 的重复启动源头。
			// brief 已注入进度（target.Progress）或本回合调过 read 工具，
			// 两种证据任一成立即可；都没有就拒绝，决策走 rejected 回路重来。
			if target.Status == NodeRunUnknown && target.Progress == nil && !transcriptEvidence(brief) {
				return fmt.Errorf("retry_node on unknown node %s requires transcript evidence "+
					"(brief progress or a router_read_session call this turn)", target.NodeID)
			}
			// 失败分级不再挡重试（确认门槛已移除）；每节点预算对 evidence_failed
			// 之外的档位一致生效 —— evidence_failed 的补做次数由契约的 MaxRepairs
			// 把关，不再叠一层每节点预算（那两个数字量的不是同一件事）。
			if target.FailureKind != SupervisionFailureEvidenceFailed && target.RetriesUsed >= cfg.MaxRetriesPerNode {
				return &supervisionBudgetError{reason: fmt.Sprintf(
					"supervision retry budget exhausted for node %s (%d/%d)", target.NodeID, target.RetriesUsed, cfg.MaxRetriesPerNode)}
			}
		case RouterActionCancelNode, RouterActionCancelRun, RouterActionCancelTask:
			if obs == nil {
				return fmt.Errorf("%s requires a supervision block; this turn has none", action.Kind)
			}
			if err := validateCancelAction(obs, action); err != nil {
				return err
			}
		case RouterActionRestoreNode:
			if obs == nil {
				return errors.New("restore_node requires a supervision block; this turn has none")
			}
			// 恢复的节点必须在本 Run 的 unknown 或 cancelled 列表里。
			// 校验层只保证动作合法性；真正的恢复由 apply 层调用 store.RestoreWorkflowNodeRun。
			if err := validateRestoreAction(obs, action); err != nil {
				return err
			}
		case RouterActionSetNodeStatus:
			if obs == nil {
				return errors.New("set_node_status requires a supervision block; this turn has none")
			}
			if err := validateSetNodeStatusAction(brief, obs, action); err != nil {
				return err
			}
		case RouterActionInterruptNode:
			if obs == nil {
				return errors.New("interrupt_node requires a supervision block; this turn has none")
			}
			if err := validateInterruptAction(obs, action); err != nil {
				return err
			}
		case RouterActionSendToNode:
			if obs == nil {
				return errors.New("send_to_node requires a supervision block; this turn has none")
			}
			if err := validateSendToNodeAction(obs, action); err != nil {
				return err
			}
		case RouterActionResumeRun:
			if obs == nil {
				return errors.New("resume_run requires a supervision block; this turn has none")
			}
			if len(obs.OpenNodes) == 0 {
				return errors.New("resume_run is not allowed: this run has no open nodes left")
			}
		case RouterActionPauseTask, RouterActionPauseRun, RouterActionResumeTask:
			// 执行层控制不依赖 supervision 开关：事实由 brief 的 Execution 快照
			// 提供，合法性由 Service.Pause/Resume 的状态机兜底。reason 可选，
			// 但有长度上限（复用 cancel 的 body 上限）。
			if len(action.Body) > routerActionBodyMaxBytes {
				return fmt.Errorf("%s reason exceeds %d bytes", action.Kind, routerActionBodyMaxBytes)
			}
		case RouterActionRetryDirect:
			if obs == nil || obs.Direct == nil {
				return errors.New("retry_direct requires a direct-turn supervision block; this turn has none")
			}
			activityID := strings.TrimSpace(action.NodeRunID)
			if activityID == "" || activityID != obs.Direct.ActivityID {
				return fmt.Errorf("retry_direct targets an unknown stalled reply (activity=%q, expected %q)",
					action.NodeRunID, obs.Direct.ActivityID)
			}
			if obs.Direct.Interrupted {
				// 重启带走的回合：旧回复已由启动对账结算成 cancelled，不会再有人
				// 推进它。所以「仍停在 pending/running」与「会话还在回复」这两个
				// 前提都不成立，只看重开次数（用户裁定至多 3 次）。
			} else {
				if obs.Direct.Status != ActivityStatusPending && obs.Direct.Status != ActivityStatusRunning {
					return fmt.Errorf("retry_direct is not allowed: reply %s is %s, not pending/running", activityID, obs.Direct.Status)
				}
			}
			limit := obs.Direct.MaxRetries
			if limit <= 0 {
				limit = supervisionDirectMaxRetries
			}
			if !obs.Direct.RetryAllowed || obs.Direct.RetriesUsed >= limit {
				return &supervisionBudgetError{reason: fmt.Sprintf(
					"supervision direct retry budget exhausted for reply %s (%d/%d)",
					activityID, obs.Direct.RetriesUsed, limit)}
			}
		case RouterActionEscalate:
			if obs == nil {
				return errors.New("escalate requires a supervision block; this turn has none")
			}
			if strings.TrimSpace(action.Body) == "" {
				return errors.New("escalate summary required")
			}
			if len(action.Body) > routerActionBodyMaxBytes {
				return fmt.Errorf("escalate summary exceeds %d bytes", routerActionBodyMaxBytes)
			}
		case RouterActionNotifyUser:
			if strings.TrimSpace(action.Body) == "" {
				return errors.New("notify_user body required")
			}
			if len(action.Body) > routerActionBodyMaxBytes {
				return fmt.Errorf("notify_user body exceeds %d bytes", routerActionBodyMaxBytes)
			}
		}
	}
	// 取消是收口动作：可以与 say / notify_user 同轮（先说明再收），但不能和
	// 重试 / 唤醒 / 答复 / 开工混在一起 —— 那等于把没解释清楚的现场留给下一条执行。
	cancels := 0
	for _, action := range actions {
		switch action.Kind {
		case RouterActionCancelNode, RouterActionCancelRun, RouterActionCancelTask:
			cancels++
		case RouterActionSay, RouterActionNotifyUser:
		default:
			if cancels > 0 {
				return fmt.Errorf("%s cannot be combined with a cancel action", action.Kind)
			}
		}
	}
	// 预算按「这一轮实际要花几个副作用动作」判，两个窗口独立：本 Run 12 个、同任务
	// 滚动一小时 20 个（用户裁定 W1 T2）。用尽时返回 typed error，回合停在
	// waiting_user 并留可见说明 —— 绝不自动取消（预算不是收口的理由）。
	if spend := supervisionSideEffectActionCount(actions); spend > 0 && obs != nil {
		if obs.ActionsThisRun+spend > cfg.MaxActionsPerRun {
			return &supervisionBudgetError{reason: fmt.Sprintf(
				"supervision action budget exhausted for this run (%d/%d actions; this turn asks for %d)",
				obs.ActionsThisRun, cfg.MaxActionsPerRun, spend)}
		}
		if obs.ActionsLastHour+spend > cfg.MaxActionsPerHour {
			return &supervisionBudgetError{reason: fmt.Sprintf(
				"supervision action budget exhausted (%d/%d actions in the last hour; this turn asks for %d)",
				obs.ActionsLastHour, cfg.MaxActionsPerHour, spend)}
		}
	}
	return nil
}

// supervisionFailedNode 按工具当轮解析出的 NodeRunID 定位失败节点；缺 ID 时
// 退回 NodeID（Reason 字段由工具填成节点名），保证手工构造的动作也能被校验。
func supervisionFailedNode(obs *SupervisionObservation, action RouterAction) (SupervisionNodeState, bool) {
	if obs == nil {
		return SupervisionNodeState{}, false
	}
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	nodeID := strings.TrimSpace(action.Reason)
	for _, nodes := range [][]SupervisionNodeState{obs.FailedNodes, obs.EvidenceFailedNodes, obs.UnknownNodes} {
		for _, node := range nodes {
			if nodeRunID != "" && node.NodeRunID == nodeRunID {
				return node, true
			}
			if nodeRunID == "" && nodeID != "" && node.NodeID == nodeID {
				return node, true
			}
		}
	}
	return SupervisionNodeState{}, false
}

// validateCancelAction 校验取消三档的参数与保护边界。最小够用原则在参数层
// 也成立：cancel_node 必须指向本轮还开着的节点，cancel_task 必须给出原因。
func validateCancelAction(obs *SupervisionObservation, action RouterAction) error {
	switch action.Kind {
	case RouterActionCancelNode:
		nodeRunID := strings.TrimSpace(action.NodeRunID)
		if nodeRunID == "" {
			return fmt.Errorf("cancel_node requires node_run_id; open nodes: %s", supervisionOpenNodeList(obs))
		}
		var target *SupervisionNodeState
		for i := range obs.OpenNodes {
			if obs.OpenNodes[i].NodeRunID == nodeRunID {
				target = &obs.OpenNodes[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("cancel_node targets a node that is not open in this run (node_run_id=%q): %s",
				nodeRunID, supervisionOpenNodeList(obs))
		}
		// 用户裁定：等待审批的节点不自动取消 —— 审批只能由人批准或驳回。
		if target.NodeKind == NodeKindHumanGate || target.Status == NodeRunWaitingUser {
			return fmt.Errorf("cancel_node is not allowed on %s (%s): a node waiting for approval can only be approved or rejected by the user",
				target.NodeID, target.NodeKind)
		}
	case RouterActionCancelRun:
		if len(obs.OpenNodes) == 0 {
			return errors.New("cancel_run is not allowed: this run has no open nodes left")
		}
		// 用户裁定：cancel_run 能关闭 waiting_user 节点（给 Router 更大自由度，减少
		// 人工介入），实现层 cancellableNodeRunStatuses 含 waiting_user。但 human_gate
		// 也停在 waiting_user —— 审批只能由人批准或驳回，不能被自动收口，所以这里
		// 显式拒绝，与 cancel_node 的保护边界一致。
		for _, node := range obs.OpenNodes {
			if node.NodeKind == NodeKindHumanGate && node.Status == NodeRunWaitingUser {
				return fmt.Errorf("cancel_run is not allowed: node %s (%s) is waiting for approval and can only be approved or rejected by the user",
					node.NodeID, node.NodeKind)
			}
		}
	case RouterActionCancelTask:
		if strings.TrimSpace(action.Body) == "" {
			return errors.New("cancel_task reason required")
		}
	}
	return nil
}

func supervisionOpenNodeList(obs *SupervisionObservation) string {
	if obs == nil || len(obs.OpenNodes) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(obs.OpenNodes))
	for _, node := range obs.OpenNodes {
		parts = append(parts, fmt.Sprintf("%s(%s)", node.NodeID, node.Status))
	}
	return strings.Join(parts, ", ")
}

func supervisionFailedNodeList(obs *SupervisionObservation) string {
	if obs == nil {
		return "none"
	}
	nodes := append(append([]SupervisionNodeState{}, obs.FailedNodes...), obs.EvidenceFailedNodes...)
	nodes = append(nodes, obs.UnknownNodes...)
	if len(nodes) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		parts = append(parts, fmt.Sprintf("%s(%s)", node.NodeID, node.FailureKind))
	}
	return strings.Join(parts, ", ")
}

// supervisionActionSplit 按模式切分动作：
//   - on：监管动作照常执行；
//   - shadow：监管动作只留在决策里（remembered），不产生任何副作用；
//   - 汇报类动作两种模式都执行。
//
// supervisionActionSplit 把决策分成「会执行」和「影子记录」两堆。
//
// 只有 shadow 是干跑：它记录本来会发生什么但不落库。off 与 on 都执行 ——
// 控制权不再要求 supervision.mode=on（用户 2026-12-16 决策），off 仍会带上
// 观测事实与预算校验，区别只在 on 保留监管提示语义。
func supervisionActionSplit(mode RouterSupervisionMode, actions []RouterAction) (applicable, shadowed []RouterAction) {
	for _, action := range actions {
		if supervisionIsWriteAction(action.Kind) && mode == RouterSupervisionShadow {
			shadowed = append(shadowed, action)
			continue
		}
		applicable = append(applicable, action)
	}
	return applicable, shadowed
}

func supervisionRestorableNodeList(obs *SupervisionObservation) string {
	if obs == nil {
		return "none"
	}
	var parts []string
	for _, node := range obs.UnknownNodes {
		parts = append(parts, fmt.Sprintf("%s(unknown)", node.NodeID))
	}
	for _, node := range obs.CancelledNodes {
		parts = append(parts, fmt.Sprintf("%s(cancelled)", node.NodeID))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func validateRestoreAction(obs *SupervisionObservation, action RouterAction) error {
	if obs == nil {
		return errors.New("restore_node requires a supervision block")
	}
	// 恢复的节点必须在本 Run 的 unknown 或 cancelled 列表里。
	for i := range obs.UnknownNodes {
		if obs.UnknownNodes[i].NodeRunID == action.NodeRunID {
			return nil
		}
	}
	for i := range obs.CancelledNodes {
		if obs.CancelledNodes[i].NodeRunID == action.NodeRunID {
			return nil
		}
	}
	return fmt.Errorf("restore_node targets node_run %s which is not a cancelled/unknown node of this run; "+
		"restorable nodes: %s", action.NodeRunID, supervisionRestorableNodeList(obs))
}

// validateSetNodeStatusAction 校验「消除临时状态」这条动作。
//
// 与 retry_node 的关键差别：retry 对 unknown 要求转录证据，是为了防止**重复启动**
// （旧尝试可能还在跑，开新的就是两份活）。定状态不开新尝试，所以不需要那道闸；
// 但要把 unknown 定成 success 必须有据可依，否则就是凭空改写结论。据的要求落在
// reason 上：工具层已经强制必填，这里再要求本回合**真的读过会话或 brief 带了进度**，
// 与 retry 用的是同一种证据口径，只是拦的对象不同。
func validateSetNodeStatusAction(brief *SituationBrief, obs *SupervisionObservation, action RouterAction) error {
	if obs == nil {
		return errors.New("set_node_status requires a supervision block")
	}
	if !settableNodeStatuses[action.Status] {
		return fmt.Errorf("set_node_status status %q is not settable (queued|success|fail|skipped)", action.Status)
	}
	if strings.TrimSpace(action.Body) == "" {
		return errors.New("set_node_status requires a reason saying what the session actually shows")
	}
	target, ok := supervisionResolvableNode(obs, action.NodeID)
	if !ok {
		return fmt.Errorf("set_node_status targets node %s which is not an unverified/cancelled/unknown/failed node of this run; "+
			"resolvable nodes: %s", action.NodeID, supervisionResolvableNodeList(obs))
	}
	// 定成 success 是最重的一步：它等于宣称活干完了、下游可以继续。必须有据。
	if action.Status == NodeRunSuccess && target.Progress == nil && !transcriptEvidence(brief) {
		return fmt.Errorf("set_node_status success on node %s requires transcript evidence "+
			"(brief progress or a router_read_session call this turn)", target.NodeID)
	}
	return nil
}

// validateInterruptAction 要求目标是本 Run 里正在运行的那一个节点。
//
// 打断只对「有活回合」的行有意义：queued 还没起、waiting_user 在等人、
// success/fail/skipped/cancelled 已经收敛 —— 对这些行调用打断是空操作，
// 校验层拒绝比让 apply 层返回 nil 更诚实（后者会让 Router 以为打断了什么）。
func validateInterruptAction(obs *SupervisionObservation, action RouterAction) error {
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return fmt.Errorf("interrupt_node requires node_run_id; running nodes: %s", supervisionRunningNodeList(obs))
	}
	if _, ok := supervisionRunningNodeByRun(obs, nodeRunID); !ok {
		return fmt.Errorf("interrupt_node targets a node that is not running in this run (node_run_id=%q): %s",
			nodeRunID, supervisionRunningNodeList(obs))
	}
	return nil
}

// validateSendToNodeAction 要求目标是本 Run 里正在运行的节点，且带话。
func validateSendToNodeAction(obs *SupervisionObservation, action RouterAction) error {
	if strings.TrimSpace(action.Body) == "" {
		return errors.New("send_to_node requires body: the words you want sent into the node session")
	}
	nodeRunID := strings.TrimSpace(action.NodeRunID)
	if nodeRunID == "" {
		return fmt.Errorf("send_to_node requires node_run_id; running nodes: %s", supervisionRunningNodeList(obs))
	}
	target, ok := supervisionRunningNodeByRun(obs, nodeRunID)
	if !ok {
		return fmt.Errorf("send_to_node targets a node that is not running in this run (node_run_id=%q): %s",
			nodeRunID, supervisionRunningNodeList(obs))
	}
	// human_gate 没有 agent 会话，话送不进去。
	if target.NodeKind == NodeKindHumanGate {
		return fmt.Errorf("send_to_node cannot reach %s: a %s node has no agent session", target.NodeID, target.NodeKind)
	}
	if len(action.Body) > routerSendBodyLimit {
		return fmt.Errorf("send_to_node body exceeds %d bytes", routerSendBodyLimit)
	}
	return nil
}

func supervisionRunningNodeByRun(obs *SupervisionObservation, nodeRunID string) (*SupervisionNodeState, bool) {
	if obs == nil {
		return nil, false
	}
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].NodeRunID == nodeRunID && obs.OpenNodes[i].Status == NodeRunRunning {
			return &obs.OpenNodes[i], true
		}
	}
	return nil, false
}
